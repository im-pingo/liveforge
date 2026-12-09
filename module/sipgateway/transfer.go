package sipgateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	sipmod "github.com/im-pingo/liveforge/module/sip"
)

// Transfer sends an in-dialog REFER asking the call's remote party to reach
// target. The peer (typically a PBX) performs the actual transfer; this node
// keeps bridging until the dialog ends.
func (gw *Gateway) Transfer(ctx context.Context, callID, target string) error {
	reqURI, err := parseTargetURI(strings.TrimSpace(target), gw.sipService.Domain())
	if err != nil {
		return err
	}
	session := gw.activeSession(callID)
	if session == nil {
		return fmt.Errorf("%w: %q", ErrCallNotFound, callID)
	}
	invite, answer, recipient, ok := session.dialogRoute()
	if !ok {
		return errors.New("SIP gateway dialog is not established")
	}
	req := sipmod.BuildInDialogRequest(invite, answer, sip.REFER, recipient, session.nextLocalCSeq(), nil, "")
	req.AppendHeader(sip.NewHeader("Refer-To", "<"+reqURI.String()+">"))
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	resp, err := gw.sipService.SendRequest(ctx, req)
	if err != nil {
		return fmt.Errorf("send REFER: %w", err)
	}
	if resp != nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		return fmt.Errorf("REFER rejected: %d %s", resp.StatusCode, resp.Reason)
	}
	return nil
}
