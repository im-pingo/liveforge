package voiceai

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

// Twilio Media Streams compatibility mode. When voiceai.protocol is "twilio",
// liveforge dials the voice backend as the Twilio side of a Media Streams
// session: it sends connected/start/media/mark/stop and accepts
// media/clear/mark/stop from the backend. Call audio on the wire is 8 kHz
// μ-law carried as base64 in JSON text frames, matching what Pipecat and
// similar agent frameworks expect from Twilio.
const (
	protocolTwilio = "twilio"
	// twilioSampleRate is the fixed Twilio Media Streams wire rate.
	twilioSampleRate = 8000
	// twilioMediaBytes is one 20 ms μ-law payload chunk.
	twilioMediaBytes = 160
	// twilioMediaMS is the duration of one media chunk.
	twilioMediaMS = 20
	// twilioDefaultAccountSID is advertised when no account SID is configured.
	twilioDefaultAccountSID = "AC00000000000000000000000000000000"
)

type twilioMediaFormat struct {
	Encoding   string `json:"encoding"`
	SampleRate int    `json:"sampleRate"`
	Channels   int    `json:"channels"`
}

type twilioStartPayload struct {
	StreamSid        string            `json:"streamSid,omitempty"`
	AccountSid       string            `json:"accountSid"`
	CallSid          string            `json:"callSid"`
	Tracks           []string          `json:"tracks"`
	MediaFormat      twilioMediaFormat `json:"mediaFormat"`
	CustomParameters map[string]string `json:"customParameters,omitempty"`
}

type twilioStartEvent struct {
	Event          string             `json:"event"`
	SequenceNumber string             `json:"sequenceNumber,omitempty"`
	Start          twilioStartPayload `json:"start"`
	StreamSid      string             `json:"streamSid"`
}

type twilioConnectedEvent struct {
	Event    string `json:"event"`
	Protocol string `json:"protocol,omitempty"`
	Version  string `json:"version,omitempty"`
}

type twilioMediaMessage struct {
	Event          string `json:"event"`
	SequenceNumber string `json:"sequenceNumber"`
	StreamSid      string `json:"streamSid"`
	Media          struct {
		Track     string `json:"track"`
		Chunk     string `json:"chunk"`
		Timestamp string `json:"timestamp"`
		Payload   string `json:"payload"`
	} `json:"media"`
}

type twilioMarkMessage struct {
	Event          string `json:"event"`
	SequenceNumber string `json:"sequenceNumber"`
	StreamSid      string `json:"streamSid"`
	Mark           struct {
		Name string `json:"name"`
	} `json:"mark"`
}

type twilioDTMFMessage struct {
	Event          string `json:"event"`
	SequenceNumber string `json:"sequenceNumber"`
	StreamSid      string `json:"streamSid"`
	DTMF           struct {
		Track string `json:"track"`
		Digit string `json:"digit"`
	} `json:"dtmf"`
}

type twilioStopMessage struct {
	Event          string `json:"event"`
	SequenceNumber string `json:"sequenceNumber"`
	StreamSid      string `json:"streamSid"`
	Stop           struct {
		AccountSid string `json:"accountSid"`
		CallSid    string `json:"callSid"`
	} `json:"stop"`
}

// twilioInboundEvent is the union of backend-to-liveforge Media Streams
// messages. Twilio itself only sends connected/start/media/mark/stop/dtmf, but
// the backend side of the compatibility session may send media/clear/mark/
// stop/dtmf.
type twilioInboundEvent struct {
	Event string `json:"event"`
	Media *struct {
		Track   string `json:"track"`
		Payload string `json:"payload"`
	} `json:"media"`
	Mark *struct {
		Name string `json:"name"`
	} `json:"mark"`
	DTMF *struct {
		Digit string `json:"digit"`
	} `json:"dtmf"`
}

func (b *bridge) twilioProtocol() bool {
	return strings.EqualFold(strings.TrimSpace(b.cfg.Protocol), protocolTwilio)
}

func (b *bridge) twilioAccountSID() string {
	if sid := strings.TrimSpace(b.cfg.Twilio.AccountSID); sid != "" {
		return sid
	}
	return twilioDefaultAccountSID
}

// twilioCallSIDFor derives the Twilio callSid advertised for a bridge. The SIP
// call ID is used when present so REST hang-ups can address the same call; a
// stable synthetic CA identifier fills in for calls without one.
func twilioCallSIDFor(callID, streamKey string) string {
	if callID = strings.TrimSpace(callID); callID != "" {
		return callID
	}
	sum := sha256.Sum256([]byte("call:" + streamKey))
	return "CA" + hex.EncodeToString(sum[:16])
}

// twilioStreamSIDFor derives a stable MZ stream identifier for a bridge.
func twilioStreamSIDFor(callID, streamKey string) string {
	sum := sha256.Sum256([]byte("stream:" + callID + "|" + streamKey))
	return "MZ" + hex.EncodeToString(sum[:16])
}

// twilioSession runs one Media Streams compatibility connection. It reports
// whether the connection was established.
func (b *bridge) twilioSession(resume bool) bool {
	dialCtx, cancelDial := context.WithTimeout(b.ctx, b.cfg.Timeout)
	conn, _, err := websocket.Dial(dialCtx, b.cfg.Endpoint, &websocket.DialOptions{HTTPHeader: headerFromMap(b.cfg.Headers)}) //nolint:bodyclose // the websocket library owns the upgrade response body
	cancelDial()
	if err != nil {
		if b.ctx.Err() == nil {
			b.module.setLastError("voiceai dial: " + err.Error())
			slog.Warn("voice backend dial failed", "module", "voiceai", "stream", b.key, "error", err)
		}
		return false
	}
	guard := &sessionConn{b: b, conn: conn}
	defer guard.close()
	conn.SetReadLimit(b.cfg.MaxMessageBytes)

	writer := &twilioWriter{
		b:          b,
		conn:       conn,
		streamSID:  twilioStreamSIDFor(b.callID, b.key),
		callSID:    twilioCallSIDFor(b.callID, b.key),
		accountSID: b.twilioAccountSID(),
	}
	if err := b.writeJSON(conn, twilioConnectedEvent{Event: "connected", Protocol: "Call", Version: "1.0.0"}); err != nil {
		if b.ctx.Err() == nil {
			b.module.setLastError("voiceai start: " + err.Error())
		}
		return false
	}
	if err := b.writeJSON(conn, writer.startEvent(resume)); err != nil {
		if b.ctx.Err() == nil {
			b.module.setLastError("voiceai start: " + err.Error())
		}
		return false
	}

	b.connected.Store(true)
	defer b.connected.Store(false)

	readCtx, readCancel := context.WithCancel(context.Background())
	defer readCancel()
	writeCtx, writeCancel := context.WithCancel(context.Background())
	defer writeCancel()
	stopWatch := guard.watch()
	defer stopWatch()

	go func() {
		defer readCancel()
		defer writeCancel()
		writer.writeLoop(writeCtx)
	}()
	b.twilioReadLoop(readCtx, conn)
	return true
}

type twilioWriter struct {
	b           *bridge
	conn        *websocket.Conn
	streamSID   string
	callSID     string
	accountSID  string
	seq         int
	chunk       int
	timestampMS int
	pending     []byte
}

func (w *twilioWriter) nextSequence() string {
	w.seq++
	return strconv.Itoa(w.seq)
}

func (w *twilioWriter) startEvent(resume bool) twilioStartEvent {
	custom := map[string]string{"stream_key": w.b.key}
	if w.b.callID != "" {
		custom["call_id"] = w.b.callID
	}
	if w.b.direction != "" {
		custom["direction"] = w.b.direction
	}
	if resume {
		custom["resume"] = "true"
	}
	if notice := w.b.noticeText(); notice != "" {
		custom["aigc_notice"] = notice
	}
	return twilioStartEvent{
		Event:          "start",
		SequenceNumber: w.nextSequence(),
		StreamSid:      w.streamSID,
		Start: twilioStartPayload{
			StreamSid:        w.streamSID,
			AccountSid:       w.accountSID,
			CallSid:          w.callSID,
			Tracks:           []string{"inbound"},
			MediaFormat:      twilioMediaFormat{Encoding: "audio/x-mulaw", SampleRate: twilioSampleRate, Channels: 1},
			CustomParameters: custom,
		},
	}
}

func (w *twilioWriter) writeLoop(ctx context.Context) {
	b := w.b
	for {
		select {
		case <-ctx.Done():
			return
		case pcm := <-b.audio:
			for _, payload := range w.encodeMedia(pcm) {
				if err := w.write(ctx, w.mediaMessage(payload)); err != nil {
					if ctx.Err() == nil {
						b.module.setLastError("voiceai write: " + err.Error())
					}
					return
				}
				b.module.framesSent.Add(1)
				b.framesSent.Add(1)
				b.module.bytesSent.Add(uint64(len(payload)))
			}
		case control := <-b.control:
			message, ok := w.controlMessage(control)
			if !ok {
				continue
			}
			if err := w.write(ctx, message); err != nil {
				if ctx.Err() == nil {
					b.module.setLastError("voiceai write: " + err.Error())
				}
				return
			}
		}
	}
}

func (w *twilioWriter) write(ctx context.Context, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, w.b.cfg.Timeout)
	defer cancel()
	return w.b.write(writeCtx, w.conn, websocket.MessageText, data)
}

// encodeMedia converts bridge-rate PCM16 into 8 kHz μ-law payloads of one
// 20 ms chunk each. Leftover bytes below a full chunk carry into the next
// chunk so the wire stays aligned to Twilio's 160-byte media payloads.
func (w *twilioWriter) encodeMedia(pcm []byte) [][]byte {
	samples, ok := pcmBytesToSamples(pcm)
	if !ok || len(samples) == 0 {
		return nil
	}
	encoded := make([]byte, len(samples))
	for i, sample := range samples {
		encoded[i] = encodeMuLaw(sample)
	}
	w.pending = append(w.pending, encoded...)
	var chunks [][]byte
	for len(w.pending) >= twilioMediaBytes {
		chunks = append(chunks, append([]byte(nil), w.pending[:twilioMediaBytes]...))
		w.pending = w.pending[twilioMediaBytes:]
	}
	if len(w.pending) == 0 {
		w.pending = nil
	}
	return chunks
}

func (w *twilioWriter) mediaMessage(payload []byte) twilioMediaMessage {
	message := twilioMediaMessage{
		Event:          "media",
		SequenceNumber: w.nextSequence(),
		StreamSid:      w.streamSID,
	}
	message.Media.Track = "inbound"
	w.chunk++
	message.Media.Chunk = strconv.Itoa(w.chunk)
	message.Media.Timestamp = strconv.Itoa(w.timestampMS)
	w.timestampMS += twilioMediaMS
	message.Media.Payload = base64.StdEncoding.EncodeToString(payload)
	return message
}

// controlMessage maps liveforge control messages onto Twilio events. Speech
// events and transfer requests have no Twilio Media Streams equivalent and
// are dropped.
func (w *twilioWriter) controlMessage(control controlMessage) (any, bool) {
	switch control.Type {
	case "dtmf":
		message := twilioDTMFMessage{Event: "dtmf", SequenceNumber: w.nextSequence(), StreamSid: w.streamSID}
		message.DTMF.Track = "inbound_track"
		message.DTMF.Digit = control.Digit
		return message, true
	case "mark":
		message := twilioMarkMessage{Event: "mark", SequenceNumber: w.nextSequence(), StreamSid: w.streamSID}
		message.Mark.Name = control.Name
		return message, true
	default:
		return nil, false
	}
}

// twilioReadLoop consumes backend Media Streams messages: media is μ-law
// agent audio to play into the call, clear flushes queued playback, mark asks
// for a playback receipt, and stop ends the call.
func (b *bridge) twilioReadLoop(ctx context.Context, conn *websocket.Conn) {
	for {
		messageType, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if messageType != websocket.MessageText {
			continue
		}
		var event twilioInboundEvent
		if json.Unmarshal(data, &event) != nil {
			continue
		}
		switch event.Event {
		case "media":
			if event.Media == nil {
				continue
			}
			payload, decodeErr := decodeTwilioMedia(event.Media.Payload)
			if decodeErr != nil || len(payload) == 0 {
				b.module.dropped.Add(1)
				continue
			}
			pcm, ok := decodeToPCM(avframe.CodecG711U, payload)
			if !ok {
				b.module.dropped.Add(1)
				continue
			}
			payloads, encodeErr := b.encoder.Encode(pcm)
			if encodeErr != nil {
				b.module.dropped.Add(1)
				continue
			}
			b.recorder.writeAgent(pcm)
			for _, callPayload := range payloads {
				if b.module.gateway == nil || !b.module.gateway.PlayAudio(b.key, callPayload) {
					b.module.dropped.Add(1)
					continue
				}
				b.module.playback.Add(1)
				b.recordTurn()
				b.marks.add(payloadDuration(b.codec, callPayload))
			}
		case "clear":
			b.stopPlayback()
			b.module.clears.Add(1)
		case "mark":
			if event.Mark != nil {
				b.requestMark(event.Mark.Name)
			}
		case "stop":
			b.cancel()
			return
		}
	}
}

func decodeTwilioMedia(payload string) ([]byte, error) {
	payload = strings.TrimSpace(payload)
	if payload == "" {
		return nil, errInvalidTwilioPayload
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(payload)
	}
	return decoded, err
}

func (b *bridge) twilioStopEvent() twilioStopMessage {
	message := twilioStopMessage{
		Event:          "stop",
		SequenceNumber: "1",
		StreamSid:      twilioStreamSIDFor(b.callID, b.key),
	}
	message.Stop.AccountSid = b.twilioAccountSID()
	message.Stop.CallSid = twilioCallSIDFor(b.callID, b.key)
	return message
}

// twilioCallsPath is the Twilio REST path Pipecat's Twilio serializer calls to
// hang up a call. The handler strips the optional .json suffix itself because
// Go's ServeMux wildcards match whole path segments only.
const twilioCallsPath = "/2010-04-01/Accounts/{account_sid}/Calls/{call_sid}"

// handleTwilioHangup serves a minimal Twilio-compatible Calls update endpoint:
// Basic auth with the account SID and configured auth token, form field
// Status=completed (or canceled). Unknown calls return Twilio error 20404 so
// clients such as Pipecat treat them as already finished.
func (m *Module) handleTwilioHangup(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !strings.EqualFold(strings.TrimSpace(cfg.Protocol), protocolTwilio) || strings.TrimSpace(cfg.Twilio.AuthToken) == "" {
		writeTwilioError(w, http.StatusNotFound, 20404, "The requested resource was not found")
		return
	}
	accountSID := strings.TrimSpace(r.PathValue("account_sid"))
	callSID := strings.TrimSuffix(strings.TrimSpace(r.PathValue("call_sid")), ".json")
	username, password, ok := r.BasicAuth()
	if !ok || !twilioCredentialEqual(username, accountSID) || !twilioCredentialEqual(password, strings.TrimSpace(cfg.Twilio.AuthToken)) {
		w.Header().Set("WWW-Authenticate", `Basic realm="liveforge"`)
		writeTwilioError(w, http.StatusUnauthorized, 20003, "Authentication Error - invalid username")
		return
	}
	if configured := strings.TrimSpace(cfg.Twilio.AccountSID); configured != "" && !twilioCredentialEqual(accountSID, configured) {
		writeTwilioError(w, http.StatusNotFound, 20404, "The requested resource was not found")
		return
	}
	if err := r.ParseForm(); err != nil {
		writeTwilioError(w, http.StatusBadRequest, 20001, "Bad request")
		return
	}
	switch strings.ToLower(strings.TrimSpace(r.FormValue("Status"))) {
	case "", "completed", "canceled":
	default:
		writeTwilioError(w, http.StatusBadRequest, 21220, "Invalid Status value")
		return
	}
	if !m.hangupTwilioCall(callSID) {
		writeTwilioError(w, http.StatusNotFound, 20404, "The requested resource was not found")
		return
	}
	writeVoiceJSON(w, http.StatusOK, map[string]any{
		"sid":         callSID,
		"account_sid": accountSID,
		"status":      "completed",
		"uri":         "/2010-04-01/Accounts/" + accountSID + "/Calls/" + callSID + ".json",
	})
}

// hangupTwilioCall stops every bridge matching a Twilio call SID (the SIP call
// ID or the synthetic CA identifier) and asks the gateway to end the call.
func (m *Module) hangupTwilioCall(callSID string) bool {
	if callSID == "" {
		return false
	}
	m.mu.Lock()
	var matched []*bridge
	for _, b := range m.bridges {
		if b.callID == callSID || twilioCallSIDFor(b.callID, b.key) == callSID {
			matched = append(matched, b)
		}
	}
	m.mu.Unlock()
	if len(matched) == 0 {
		return false
	}
	for _, b := range matched {
		b.stop()
	}
	for _, b := range matched {
		b.wait()
	}
	if hanger, ok := m.gateway.(interface{ Hangup(string) error }); ok && hanger != nil {
		for _, b := range matched {
			if strings.TrimSpace(b.callID) != "" {
				_ = hanger.Hangup(b.callID)
			}
		}
	}
	if quota := m.quotaService(); quota != nil {
		quota.ReleaseVoiceCall(callSID)
	}
	return true
}

func twilioCredentialEqual(got, want string) bool {
	return len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func writeTwilioError(w http.ResponseWriter, status, code int, message string) {
	writeVoiceJSON(w, status, map[string]any{"code": code, "message": message, "status": status})
}
