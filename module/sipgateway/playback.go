package sipgateway

import (
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/rtp"
)

const (
	// playbackQueueDepth holds about two seconds of 20 ms audio frames.
	playbackQueueDepth = 100
	// playbackFrameBytes is one 20 ms G.711 payload (8 samples per millisecond).
	playbackFrameBytes = 160
	// playbackTick paces one queued payload per 20 ms of call audio.
	playbackTick = 20 * time.Millisecond
	// playbackSampleRate is the G.711 clock rate.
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
func (cs *CallSession) playbackLoop() {
	if cs.codec.ClockRate != playbackSampleRate {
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
		// that would play it faster than real time.
		chunk := len(pending)
		if chunk > playbackFrameBytes {
			chunk = playbackFrameBytes
		}
		payload := pending[:chunk]
		pending = pending[chunk:]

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
		dts += int64(len(payload)) * 1000 / playbackSampleRate
	}
}
