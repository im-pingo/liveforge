package httpstream

import (
	"testing"
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
	"github.com/im-pingo/liveforge/pkg/util"
)

type fmp4PumpGate struct {
	reached chan struct{}
	allow   chan struct{}
}

// A transcoded-audio fMP4 subscriber reads transformed audio from history
// (DTS 20..560) while the live source starts at a later DTS (video 800, 900).
// Both pumps race on the shared input channel, so the live video can reach the
// muxer before the history audio. The batcher must emit the history audio in
// every arrival order instead of holding it until a video frame past the audio
// timeline arrives.
func TestFMP4MuxerFlushesHistoryAudioRegardlessOfArrivalOrder(t *testing.T) {
	const historyAudioFrames = 28
	for _, order := range []string{"audio-first", "video-first", "videos-first"} {
		t.Run(order, func(t *testing.T) {
			stream := newMuxerWorkerStream(t, 0)
			snapshot := stream.StartupSnapshot()
			inst, outputReader := newMuxerWorkerInstance(stream)

			sourceRing := util.NewRingBuffer[*avframe.AVFrame](16)
			audioRing := util.NewRingBuffer[*avframe.AVFrame](64)
			plan := muxerAudioPlan{
				mode:  muxerAudioTranscode,
				codec: avframe.CodecAAC,
				sequenceHeader: avframe.NewAVFrame(
					avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader,
					0, 0, []byte{0x12, 0x10},
				),
			}

			release := make(chan struct{})
			gates := map[muxerWorkerInputKind]*fmp4PumpGate{
				muxerWorkerInputDirectSource:     {reached: make(chan struct{}, 1), allow: make(chan struct{})},
				muxerWorkerInputTransformedAudio: {reached: make(chan struct{}, 1), allow: make(chan struct{})},
			}
			input := newMuxerWorkerLiveInputWithHooks(
				sourceRing.NewReaderAt(0), audioRing.NewReaderAt(0), func() {}, plan,
				muxerWorkerInputHooks{
					beforeRead: func(kind muxerWorkerInputKind) {
						g := gates[kind]
						select {
						case g.reached <- struct{}{}:
						default:
						}
						select {
						case <-g.allow:
						case <-release:
						}
					},
				},
			)
			workerDone := make(chan struct{})
			go func() {
				new(Module).runFMP4MuxerInput(inst, stream, snapshot, plan, input)
				close(workerDone)
			}()

			initData := waitForMuxerInit(t, inst)
			readMuxerPacket(t, outputReader) // Cached GOP replay.

			seqHeader := avframe.NewAVFrame(
				avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeSequenceHeader,
				0, 0, []byte{0x12, 0x10},
			)
			seqHeader.AudioCodecEpoch = 1
			seqHeader.AudioProvenance = avframe.FrameProvenanceTranscoded
			audioRing.Write(seqHeader)
			for i := range historyAudioFrames {
				dts := int64(20 + i*20)
				frame := avframe.NewAVFrame(
					avframe.MediaTypeAudio, avframe.CodecAAC, avframe.FrameTypeInterframe,
					dts, dts, []byte{0x21, byte(i)},
				)
				frame.AudioCodecEpoch = 1
				frame.AudioProvenance = avframe.FrameProvenanceTranscoded
				audioRing.Write(frame)
			}
			sourceRing.Write(avframe.NewAVFrame(
				avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
				800, 800, avccInterframePayload([]byte{0x08}),
			))
			sourceRing.Write(avframe.NewAVFrame(
				avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeInterframe,
				900, 900, avccInterframePayload([]byte{0x09}),
			))

			// Both pumps park on the gate before their first read so the test
			// controls the exact delivery order into the muxer.
			for _, kind := range []muxerWorkerInputKind{muxerWorkerInputDirectSource, muxerWorkerInputTransformedAudio} {
				select {
				case <-gates[kind].reached:
				case <-time.After(time.Second):
					t.Fatalf("pump %v did not reach beforeRead", kind)
				}
			}
			step := func(kind muxerWorkerInputKind, count int) {
				t.Helper()
				for range count {
					select {
					case gates[kind].allow <- struct{}{}:
					case <-time.After(time.Second):
						t.Fatalf("pump %v did not accept allow", kind)
					}
					select {
					case <-gates[kind].reached:
					case <-time.After(time.Second):
						t.Fatalf("pump %v did not return to beforeRead", kind)
					}
				}
			}

			switch order {
			case "audio-first":
				step(muxerWorkerInputTransformedAudio, 1+historyAudioFrames) // header + history audio.
				step(muxerWorkerInputDirectSource, 2)                        // video 800, 900.
			case "video-first":
				step(muxerWorkerInputDirectSource, 1)                        // video 800.
				step(muxerWorkerInputTransformedAudio, 1+historyAudioFrames) // header + history audio.
				step(muxerWorkerInputDirectSource, 1)                        // video 900.
			case "videos-first":
				step(muxerWorkerInputDirectSource, 2)                        // video 800, 900.
				step(muxerWorkerInputTransformedAudio, 1+historyAudioFrames) // header + history audio.
			}

			demuxer, err := fmp4.NewDemuxer(initData)
			if err != nil {
				t.Fatalf("create fMP4 demuxer: %v", err)
			}
			var frames []*avframe.AVFrame
			collect := func() {
				for {
					packet, ok := outputReader.TryRead()
					if !ok {
						return
					}
					parsed, err := demuxer.Parse(packet)
					if err != nil {
						t.Fatalf("demux fMP4 packet: %v", err)
					}
					frames = append(frames, parsed...)
				}
			}
			audioDTS := func() []int64 {
				var dts []int64
				for _, frame := range frames {
					if frame != nil && frame.FrameType != avframe.FrameTypeSequenceHeader && frame.MediaType.IsAudio() {
						dts = append(dts, frame.DTS)
					}
				}
				return dts
			}
			wantAudioDTS := make([]int64, 0, historyAudioFrames)
			for i := range historyAudioFrames {
				wantAudioDTS = append(wantAudioDTS, int64(20+i*20))
			}

			// History audio must reach the output before the inputs close. The
			// trailing backfill batch may wait for the next non-late frame or
			// clean end, so only require a non-empty prefix of the sequence.
			deadline := time.Now().Add(2 * time.Second)
			for len(audioDTS()) == 0 && time.Now().Before(deadline) {
				collect()
				if len(audioDTS()) == 0 {
					time.Sleep(time.Millisecond)
				}
			}
			gotAudioDTS := audioDTS()
			if len(gotAudioDTS) == 0 || len(gotAudioDTS) > len(wantAudioDTS) {
				t.Fatalf("history audio DTS before close = %v, want a non-empty prefix of %v", gotAudioDTS, wantAudioDTS)
			}
			for i, dts := range gotAudioDTS {
				if dts != wantAudioDTS[i] {
					t.Fatalf("history audio DTS before close = %v, want a prefix of %v", gotAudioDTS, wantAudioDTS)
				}
			}

			close(release)
			sourceRing.Close()
			audioRing.Close()
			select {
			case <-workerDone:
			case <-time.After(2 * time.Second):
				t.Fatal("fmp4 worker did not stop after rings closed")
			}
			collect()
			assertFMP4DTSSequence(t, "history audio", audioDTS(), wantAudioDTS)
			var gotVideoDTS []int64
			for _, frame := range frames {
				if frame != nil && frame.FrameType != avframe.FrameTypeSequenceHeader && frame.MediaType.IsVideo() {
					gotVideoDTS = append(gotVideoDTS, frame.DTS)
				}
			}
			assertFMP4DTSSequence(t, "live video", gotVideoDTS, []int64{800, 900})
			close(inst.Done)
		})
	}
}

func assertFMP4DTSSequence(t *testing.T, label string, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s DTS = %v, want %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s DTS = %v, want %v", label, got, want)
		}
	}
}
