package gb28181

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/im-pingo/liveforge/pkg/sdp"
)

// buildTestWAV encodes interleaved 16-bit PCM samples as a RIFF/WAVE file.
//
//nolint:gosec // G115: WAV header fields are small, test-controlled values.
func buildTestWAV(samples []int16, sampleRate, channels int) []byte {
	var data bytes.Buffer
	for _, sample := range samples {
		_ = binary.Write(&data, binary.LittleEndian, sample)
	}
	pcm := data.Bytes()
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(36+len(pcm)))
	out.WriteString("WAVE")
	out.WriteString("fmt ")
	_ = binary.Write(&out, binary.LittleEndian, uint32(16))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(channels))
	_ = binary.Write(&out, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&out, binary.LittleEndian, uint32(sampleRate*channels*2))
	_ = binary.Write(&out, binary.LittleEndian, uint16(channels*2))
	_ = binary.Write(&out, binary.LittleEndian, uint16(16))
	out.WriteString("data")
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(pcm)))
	out.Write(pcm)
	return out.Bytes()
}

func rawPCM16(samples []int16) []byte {
	var buf bytes.Buffer
	for _, sample := range samples {
		_ = binary.Write(&buf, binary.LittleEndian, sample)
	}
	return buf.Bytes()
}

func TestDecodeBroadcastAudioWAVMono(t *testing.T) {
	want := []int16{0, 1000, -1000, 32767, -32768, 123}
	got, err := decodeBroadcastAudio(buildTestWAV(want, broadcastSampleRate, 1), "audio/wav")
	if err != nil {
		t.Fatalf("decode WAV: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("decoded samples = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sample %d = %d, want %d", i, got[i], want[i])
		}
	}
}

func TestDecodeBroadcastAudioWAVStereoDownmix(t *testing.T) {
	interleaved := []int16{100, 300, -100, -300, 1000, 1000}
	got, err := decodeBroadcastAudio(buildTestWAV(interleaved, broadcastSampleRate, 2), "audio/wav")
	if err != nil {
		t.Fatalf("decode stereo WAV: %v", err)
	}
	want := []int16{200, -200, 1000}
	if len(got) != len(want) {
		t.Fatalf("decoded samples = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sample %d = %d, want %d", i, got[i], want[i])
		}
	}
}

func TestDecodeBroadcastAudioWAVResamplesTo8k(t *testing.T) {
	samples := []int16{0, 1000, 2000, 3000, 4000}
	got, err := decodeBroadcastAudio(buildTestWAV(samples, 16000, 1), "audio/wav")
	if err != nil {
		t.Fatalf("decode 16k WAV: %v", err)
	}
	want := []int16{0, 2000}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("resampled = %v, want %v", got, want)
	}
}

func TestDecodeBroadcastAudioWAVIgnoresContentType(t *testing.T) {
	want := []int16{1, -1}
	got, err := decodeBroadcastAudio(buildTestWAV(want, broadcastSampleRate, 1), "application/octet-stream")
	if err != nil {
		t.Fatalf("decode WAV with octet-stream type: %v", err)
	}
	if len(got) != 2 || got[0] != 1 || got[1] != -1 {
		t.Fatalf("decoded = %v, want %v", got, want)
	}
}

func TestDecodeBroadcastAudioRawPCM16(t *testing.T) {
	samples := []int16{0, 500, -500, 32767}
	cases := []struct {
		name        string
		contentType string
		data        []byte
		rate        int
	}{
		{"octet-stream", "application/octet-stream", rawPCM16(samples), 8000},
		{"audio-l16", "audio/l16", rawPCM16(samples), 8000},
		{"audio-pcm", "audio/pcm; rate=8000", rawPCM16(samples), 8000},
		{"audio-raw", "audio/raw", rawPCM16(samples), 8000},
		{"empty-content-type", "", rawPCM16(samples), 8000},
		{"resampled-16k", "audio/l16;rate=16000", rawPCM16(samples), 16000},
		{"quoted-rate", `audio/l16;rate="16000"`, rawPCM16(samples), 16000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeBroadcastAudio(tc.data, tc.contentType)
			if err != nil {
				t.Fatalf("decode raw PCM: %v", err)
			}
			want := resampleBroadcastPCM(samples, tc.rate)
			if len(got) != len(want) {
				t.Fatalf("decoded samples = %d, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("sample %d = %d, want %d", i, got[i], want[i])
				}
			}
		})
	}
}

func TestResampleBroadcastPCMIdentityAndEmpty(t *testing.T) {
	samples := []int16{1, 2, 3}
	if got := resampleBroadcastPCM(samples, broadcastSampleRate); len(got) != 3 || got[0] != 1 || got[2] != 3 {
		t.Fatalf("identity resample = %v", got)
	}
	if got := resampleBroadcastPCM(nil, 16000); len(got) != 0 {
		t.Fatalf("empty resample = %v, want empty", got)
	}
	// Too few samples to produce any 8 kHz output.
	if got := resampleBroadcastPCM([]int16{100}, 16000); len(got) != 0 {
		t.Fatalf("single-sample 16k resample = %v, want empty", got)
	}
}

func TestDecodeBroadcastAudioRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name        string
		data        []byte
		contentType string
		wantErr     error
	}{
		{"empty", nil, "audio/wav", ErrVoiceBroadcastInvalid},
		{"odd-raw-length", []byte{1, 2, 3}, "audio/l16", ErrVoiceBroadcastInvalid},
		{"invalid-rate", rawPCM16([]int16{1, 2}), "audio/l16;rate=abc", ErrVoiceBroadcastInvalid},
		{"rate-too-low", rawPCM16([]int16{1, 2}), "audio/l16;rate=999", ErrVoiceBroadcastInvalid},
		{"rate-too-high", rawPCM16([]int16{1, 2}), "audio/l16;rate=192001", ErrVoiceBroadcastInvalid},
		{"unsupported-audio-mpeg", rawPCM16([]int16{1, 2}), "audio/mpeg", ErrVoiceBroadcastUnsupportedAudio},
		{"unsupported-text", rawPCM16([]int16{1, 2}), "text/plain", ErrVoiceBroadcastUnsupportedAudio},
		{"wav-header-only", []byte("RIFF\x00\x00\x00\x00WAVE"), "audio/wav", ErrVoiceBroadcastInvalid},
		{"wav-empty-data", buildTestWAV(nil, broadcastSampleRate, 1), "audio/wav", ErrVoiceBroadcastInvalid},
		{"wav-bad-rate", buildTestWAV([]int16{1, 2}, 500, 1), "audio/wav", ErrVoiceBroadcastInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeBroadcastAudio(tc.data, tc.contentType)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestDecodeBroadcastAudioRejectsUnsupportedWAVFormats(t *testing.T) {
	mono := buildTestWAV([]int16{1, 2, 3, 4}, broadcastSampleRate, 1)

	float := append([]byte(nil), mono...)
	binary.LittleEndian.PutUint16(float[20:22], 3) // IEEE float format tag
	if _, err := decodeBroadcastAudio(float, "audio/wav"); !errors.Is(err, ErrVoiceBroadcastUnsupportedAudio) {
		t.Fatalf("float WAV error = %v, want unsupported audio", err)
	}

	eightBit := append([]byte(nil), mono...)
	binary.LittleEndian.PutUint16(eightBit[34:36], 8)
	if _, err := decodeBroadcastAudio(eightBit, "audio/wav"); !errors.Is(err, ErrVoiceBroadcastUnsupportedAudio) {
		t.Fatalf("8-bit WAV error = %v, want unsupported audio", err)
	}

	threeChannels := buildTestWAV([]int16{1, 2, 3, 4, 5, 6}, broadcastSampleRate, 3)
	if _, err := decodeBroadcastAudio(threeChannels, "audio/wav"); !errors.Is(err, ErrVoiceBroadcastUnsupportedAudio) {
		t.Fatalf("3-channel WAV error = %v, want unsupported audio", err)
	}
}

func TestDecodeBroadcastAudioWAVClampsTruncatedDataChunk(t *testing.T) {
	wav := buildTestWAV([]int16{100, 200, 300, 400}, broadcastSampleRate, 1)
	truncated := wav[:len(wav)-1] // last sample loses one byte
	got, err := decodeBroadcastAudio(truncated, "audio/wav")
	if err != nil {
		t.Fatalf("decode truncated WAV: %v", err)
	}
	if len(got) != 3 || got[0] != 100 || got[1] != 200 || got[2] != 300 {
		t.Fatalf("decoded truncated WAV = %v, want [100 200 300]", got)
	}
}

func TestG711EncoderReferenceValues(t *testing.T) {
	cases := []struct {
		name   string
		sample int16
		alaw   byte
		mulaw  byte
	}{
		{"silence", 0, alawSilence, mulawSilence},
		{"positive-full-scale", 32767, 0xAA, 0x80},
		{"negative-full-scale", -32768, 0x2A, 0x00},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := encodeALawSample(tc.sample); got != tc.alaw {
				t.Fatalf("A-law(%d) = 0x%02x, want 0x%02x", tc.sample, got, tc.alaw)
			}
			if got := encodeMuLawSample(tc.sample); got != tc.mulaw {
				t.Fatalf("mu-law(%d) = 0x%02x, want 0x%02x", tc.sample, got, tc.mulaw)
			}
		})
	}
}

func TestEncodeBroadcastG711UsesCodec(t *testing.T) {
	samples := []int16{0, 0, 0}
	pcma := encodeBroadcastG711(samples, broadcastCodecPCMA())
	if !bytes.Equal(pcma, []byte{alawSilence, alawSilence, alawSilence}) {
		t.Fatalf("PCMA silence = %x", pcma)
	}
	pcmu := encodeBroadcastG711(samples, broadcastCodecPCMU())
	if !bytes.Equal(pcmu, []byte{mulawSilence, mulawSilence, mulawSilence}) {
		t.Fatalf("PCMU silence = %x", pcmu)
	}
	fallback := encodeBroadcastG711(samples, broadcastCodec{})
	if !bytes.Equal(fallback, []byte{alawSilence, alawSilence, alawSilence}) {
		t.Fatalf("nil encoder fallback = %x, want A-law silence", fallback)
	}
}

func TestSplitBroadcastFramesPadsFinalFrame(t *testing.T) {
	codec := broadcastCodecPCMA()
	if frames := splitBroadcastFrames(nil, codec); frames != nil {
		t.Fatalf("empty split = %v, want nil", frames)
	}

	exact := make([]byte, 2*broadcastFrameBytes)
	for i := range exact {
		exact[i] = byte(i)
	}
	frames := splitBroadcastFrames(exact, codec)
	if len(frames) != 2 {
		t.Fatalf("exact frames = %d, want 2", len(frames))
	}
	for i, frame := range frames {
		if len(frame) != broadcastFrameBytes {
			t.Fatalf("frame %d len = %d, want %d", i, len(frame), broadcastFrameBytes)
		}
		if !bytes.Equal(frame, exact[i*broadcastFrameBytes:(i+1)*broadcastFrameBytes]) {
			t.Fatalf("frame %d payload mismatch", i)
		}
	}

	short := make([]byte, broadcastFrameBytes+40)
	for i := range short {
		short[i] = 0x11
	}
	padded := splitBroadcastFrames(short, codec)
	if len(padded) != 2 {
		t.Fatalf("padded frames = %d, want 2", len(padded))
	}
	if len(padded[1]) != broadcastFrameBytes {
		t.Fatalf("padded frame len = %d, want %d", len(padded[1]), broadcastFrameBytes)
	}
	for i := 0; i < 40; i++ {
		if padded[1][i] != 0x11 {
			t.Fatalf("padded frame byte %d = 0x%02x, want 0x11", i, padded[1][i])
		}
	}
	for i := 40; i < broadcastFrameBytes; i++ {
		if padded[1][i] != alawSilence {
			t.Fatalf("padded frame silence byte %d = 0x%02x, want 0x%02x", i, padded[1][i], alawSilence)
		}
	}

	mulawPadded := splitBroadcastFrames([]byte{0x01}, broadcastCodecPCMU())
	if len(mulawPadded) != 1 || mulawPadded[0][0] != 0x01 || mulawPadded[0][broadcastFrameBytes-1] != mulawSilence {
		t.Fatalf("mu-law padded frame = %x", mulawPadded)
	}
}

func TestNormalizeBroadcastCodec(t *testing.T) {
	cases := []struct {
		name        string
		wantOK      bool
		wantName    string
		wantPayload uint8
		wantRTPMap  string
	}{
		{"", true, "pcma", 8, "PCMA"},
		{"pcma", true, "pcma", 8, "PCMA"},
		{"PCMA", true, "pcma", 8, "PCMA"},
		{"g711a", true, "pcma", 8, "PCMA"},
		{" A-law ", true, "pcma", 8, "PCMA"},
		{"pcmu", true, "pcmu", 0, "PCMU"},
		{"G711U", true, "pcmu", 0, "PCMU"},
		{"mu-law", true, "pcmu", 0, "PCMU"},
		{"opus", false, "", 0, ""},
		{"g722", false, "", 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			codec, ok := normalizeBroadcastCodec(tc.name)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if codec.name != tc.wantName || codec.payloadType != tc.wantPayload || codec.rtpmapName != tc.wantRTPMap {
				t.Fatalf("codec = %+v", codec)
			}
			if codec.clockRate != broadcastSampleRate {
				t.Fatalf("clock rate = %d, want %d", codec.clockRate, broadcastSampleRate)
			}
		})
	}
}

func TestBroadcastCodecFromOffer(t *testing.T) {
	parseAudio := func(t *testing.T, mediaLines string) *sdp.MediaDescription {
		t.Helper()
		body := "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=test\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" + mediaLines + "\r\n"
		offer, err := sdp.Parse([]byte(body))
		if err != nil {
			t.Fatalf("parse SDP: %v", err)
		}
		audio := findAudioMedia(offer)
		if audio == nil {
			t.Fatal("offer has no audio media")
		}
		return audio
	}
	cases := []struct {
		name       string
		media      string
		configured string
		wantOK     bool
		wantName   string
	}{
		{"configured-pcma-offered", "m=audio 4000 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000", "pcma", true, "pcma"},
		{"configured-pcmu-falls-back-to-pcma", "m=audio 4000 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000", "pcmu", true, "pcma"},
		{"pcma-preferred-over-pcmu", "m=audio 4000 RTP/AVP 0 8", "pcma", true, "pcma"},
		{"pcmu-configured", "m=audio 4000 RTP/AVP 0 8", "pcmu", true, "pcmu"},
		{"only-pcmu", "m=audio 4000 RTP/AVP 0", "pcma", true, "pcmu"},
		{"dynamic-pt-rtpmap-pcma", "m=audio 4000 RTP/AVP 98\r\na=rtpmap:98 PCMA/8000", "pcma", true, "pcma"},
		{"dynamic-pt-rtpmap-pcmu", "m=audio 4000 RTP/AVP 97\r\na=rtpmap:97 PCMU/8000", "pcma", true, "pcmu"},
		{"unsupported-opus", "m=audio 4000 RTP/AVP 111\r\na=rtpmap:111 opus/48000/2", "pcma", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			codec, ok := broadcastCodecFromOffer(parseAudio(t, tc.media), tc.configured)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && codec.name != tc.wantName {
				t.Fatalf("codec = %q, want %q", codec.name, tc.wantName)
			}
		})
	}
}
