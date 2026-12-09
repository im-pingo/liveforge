package sipgateway

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/core"
	sipmod "github.com/im-pingo/liveforge/module/sip"
)

// ErrInvalidDTMF indicates a malformed DTMF digit or duration.
var ErrInvalidDTMF = errors.New("SIP gateway DTMF digit is invalid")

const dtmfRelayContentType = "application/dtmf-relay"

// validDTMFDigit reports whether digit is one RFC 4733 telephone-event digit.
func validDTMFDigit(digit string) bool {
	if len(digit) != 1 {
		return false
	}
	char := digit[0]
	switch {
	case char >= '0' && char <= '9', char == '*', char == '#':
		return true
	case char >= 'A' && char <= 'D':
		return true
	}
	return false
}

// handleInfo accepts in-dialog SIP INFO DTMF relays, responds, and publishes
// EventCallDTMF so voice bridges and webhooks see the key press.
func (gw *Gateway) handleInfo(req *sip.Request, tx sip.ServerTransaction) {
	callID := ""
	if header := req.CallID(); header != nil {
		callID = header.Value()
	}
	session := gw.activeSession(callID)
	if session == nil {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 481, "Call/Transaction Does Not Exist", nil))
		return
	}
	digit, durationMS, isDTMF := parseDTMFRelay(req)
	if !isDTMF {
		// Session-refresh and other INFO bodies are acknowledged but ignored.
		_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
		return
	}
	if !validDTMFDigit(digit) {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 400, "Bad Request", nil))
		return
	}
	_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))

	publisherID := ""
	session.mu.RLock()
	if session.publisher != nil {
		publisherID = session.publisher.ID()
	}
	session.mu.RUnlock()
	if gw.eventBus == nil {
		return
	}
	if err := gw.eventBus.EmitAsync(core.EventCallDTMF, &core.EventContext{
		StreamKey:   session.streamKey,
		PublisherID: publisherID,
		Protocol:    "sip",
		Extra:       map[string]any{"call_id": callID, "digit": digit, "duration_ms": durationMS},
	}); err != nil {
		gw.metrics.setupFailures.Add(1)
	}
}

// parseDTMFRelay reads application/dtmf-relay (Signal=5, Duration=160) and
// bare application/dtmf bodies.
func parseDTMFRelay(req *sip.Request) (string, int, bool) {
	body := strings.TrimSpace(string(req.Body()))
	if body == "" {
		return "", 0, false
	}
	contentType := ""
	if header := req.ContentType(); header != nil {
		contentType = strings.ToLower(header.Value())
	}
	relay := strings.HasPrefix(contentType, "application/dtmf-relay") ||
		strings.Contains(strings.ToLower(body), "signal")
	if !relay {
		if strings.HasPrefix(contentType, "application/dtmf") {
			return strings.ToUpper(strings.TrimSpace(body)), 0, true
		}
		return "", 0, false
	}
	digit := ""
	durationMS := 0
	for _, line := range strings.Split(body, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "signal":
			digit = strings.ToUpper(strings.TrimSpace(value))
		case "duration":
			if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && parsed >= 0 && parsed <= 60000 {
				durationMS = parsed
			}
		}
	}
	return digit, durationMS, true
}

// SendDTMF sends one in-dialog INFO DTMF relay to the call's remote party.
func (gw *Gateway) SendDTMF(ctx context.Context, callID, digit string, duration time.Duration) error {
	digit = strings.ToUpper(strings.TrimSpace(digit))
	if !validDTMFDigit(digit) {
		return fmt.Errorf("%w: %q", ErrInvalidDTMF, digit)
	}
	if duration <= 0 {
		duration = 160 * time.Millisecond
	}
	if duration > time.Minute {
		duration = time.Minute
	}
	session := gw.activeSession(callID)
	if session == nil {
		return fmt.Errorf("%w: %q", ErrCallNotFound, callID)
	}
	invite, answer, recipient, ok := session.dialogRoute()
	if !ok {
		return errors.New("SIP gateway dialog is not established")
	}
	body := fmt.Sprintf("Signal=%s\r\nDuration=%d\r\n", digit, duration.Milliseconds())
	req := sipmod.BuildInDialogRequest(invite, answer, sip.INFO, recipient, session.nextLocalCSeq(), []byte(body), dtmfRelayContentType)
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	if _, err := gw.sipService.SendRequest(ctx, req); err != nil {
		return fmt.Errorf("send INFO: %w", err)
	}
	return nil
}

// dialogRoute returns the messages and remote target needed to address an
// in-dialog request.
func (cs *CallSession) dialogRoute() (*sip.Request, *sip.Response, sip.Uri, bool) {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	invite, answer := cs.dialogInvite, cs.dialogAnswer
	if invite == nil || answer == nil {
		return nil, nil, sip.Uri{}, false
	}
	if cs.direction == "inbound" {
		if contact := invite.Contact(); contact != nil {
			return invite, answer, contact.Address, true
		}
		if from := invite.From(); from != nil {
			return invite, answer, from.Address, true
		}
		return nil, nil, sip.Uri{}, false
	}
	return invite, answer, invite.Recipient, true
}

// nextLocalCSeq allocates the next local CSeq for an in-dialog request. The
// server side starts at 1; the client side continues after its INVITE.
func (cs *CallSession) nextLocalCSeq() uint32 {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.localCSeq == 0 {
		if cs.direction == "outbound" && cs.dialogInvite != nil && cs.dialogInvite.CSeq() != nil {
			cs.localCSeq = cs.dialogInvite.CSeq().SeqNo + 1
		} else {
			cs.localCSeq = 1
		}
	}
	seq := cs.localCSeq
	cs.localCSeq++
	return seq
}

func (cs *CallSession) setDialogRoute(invite *sip.Request, answer *sip.Response) {
	cs.mu.Lock()
	cs.dialogInvite = invite
	cs.dialogAnswer = answer
	cs.mu.Unlock()
}
