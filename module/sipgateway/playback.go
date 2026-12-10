package sipgateway

import (
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/rtp"
)

const (
	// playbackQueueDepth holds about two seconds of 20 ms audio frames.
	playbackQueueDepth = 100
	// playbackFrameBytes is one 20 ms G.711 or G.722 payload (160 compressed
	// bytes: 8 samples per millisecond at the RTP clock rate).
	playbackFrameBytes = 160
	// playbackTick paces one queued payload per 20 ms of call audio.
	playbackTick = 20 * time.Millisecond
	// playbackSampleRate is the G.711 and G.722 RTP clock rate.
	playbackSampleRate = 8000
)

// queuePlayback copies one encoded audio payload for delivery to the caller.
// The queue is bounded; when it is full the newest payload is dropped so a
// slow consumer cannot grow call memory or delay RTP pacing.
func (cs *CallSession) queuePlayback(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	frame := make([]byte, len(payload))
	copy(frame, payload)
	select {
	case cs.playback <- frame:
		return true
	default:
		return false
	}
}

// clearPlayback discards queued playback audio, for example when the voice
// backend signals a barge-in.
func (cs *CallSession) clearPlayback() {
	for {
		select {
		case <-cs.playback:
		default:
			return
		}
	}
}

func (cs *CallSession) dequeuePlayback() []byte {
	select {
	case payload := <-cs.playback:
		return payload
	default:
		return nil
	}
}

// playbackLoop paces queued payloads to the caller as RTP audio. It is a
// single writer for the inbound direction: the receive path never sends.
// G.711 and G.722 payloads are byte-sliced into 20 ms packets; Opus packets
// are already framed by the codec and are sent whole at the same cadence.
func (cs *CallSession) playbackLoop() {
	framed := cs.codec.Codec == avframe.CodecOpus
	switch cs.codec.Codec {
	case avframe.CodecG711U, avframe.CodecG711A, avframe.CodecG722, avframe.CodecOpus:
	default:
		return
	}
	packetizer, err := rtp.NewPacketizer(cs.codec.Codec)
	if err != nil {
		return
	}
	session := rtp.NewSession(uint8(cs.codec.PT), uint32(cs.codec.ClockRate)) //nolint:gosec // the negotiated payload type is in [0, 127]
	ticker := time.NewTicker(playbackTick)
	defer ticker.Stop()

	var dts int64
	var pending []byte
	for {
		select {
		case <-cs.mediaClosed:
			return
		case <-ticker.C:
		}

		if len(pending) == 0 {
			pending = cs.dequeuePlayback()
		}
		if len(pending) == 0 {
			continue
		}
		// A backend chunk larger than 20 ms must not be sent in one tick;
		// that would play it faster than real time. Opus frames cannot be
		// split byte-wise, and the encoder emits one packet per tick.
		var payload []byte
		stepMS := int64(playbackTick / time.Millisecond)
		if framed {
			payload = pending
			pending = nil
		} else {
			chunk := len(pending)
			if chunk > playbackFrameBytes {
				chunk = playbackFrameBytes
			}
			payload = pending[:chunk]
			pending = pending[chunk:]
			stepMS = int64(len(payload)) * 1000 / playbackSampleRate
		}

		cs.mu.RLock()
		conn, rtcpConn, remoteAddr := cs.conn, cs.rtcpConn, cs.remoteAddr
		cs.mu.RUnlock()
		if conn == nil || remoteAddr == nil {
			return
		}

		cs.sendMu.Lock()
		frame := avframe.NewAVFrame(avframe.MediaTypeAudio, cs.codec.Codec, avframe.FrameTypeInterframe, dts, dts, payload)
		ok := cs.sendFrame(frame, packetizer, session, conn, rtcpConn, remoteAddr, &cs.rtcpSender)
		cs.sendMu.Unlock()
		if !ok {
			return
		}
		dts += stepMS
	}
}
