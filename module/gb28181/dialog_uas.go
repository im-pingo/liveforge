package gb28181

import (
	"net"
	"strconv"
	"strings"

	"github.com/emiago/sipgo/sip"
)

// uasDialog captures the server side of an INVITE dialog so LiveForge can send
// in-dialog requests (BYE) toward the peer that created the dialog.
type uasDialog struct {
	invite    *sip.Request
	response  *sip.Response
	callID    string
	remoteURI sip.Uri
	transport string
}

func newUASDialog(invite *sip.Request, response *sip.Response) *uasDialog {
	if invite == nil || response == nil {
		return nil
	}
	d := &uasDialog{invite: invite, response: response, transport: "udp"}
	if callID := invite.CallID(); callID != nil {
		d.callID = callID.Value()
	}
	if uri, ok := dialogRemoteTarget(invite); ok {
		d.remoteURI = uri
	}
	if via := invite.Via(); via != nil && via.Transport != "" {
		d.transport = strings.ToLower(via.Transport)
	}
	return d
}

// dialogRemoteTarget resolves the remote target URI of an incoming dialog:
// the INVITE Contact when present, otherwise the From user at the packet
// source address.
func dialogRemoteTarget(invite *sip.Request) (sip.Uri, bool) {
	if contact := invite.GetHeader("Contact"); contact != nil {
		if uri, ok := parseSIPContactURI(contact.Value()); ok {
			return uri, true
		}
	}
	host := extractIP(invite.Source())
	port := 5060
	if splitHost, portStr, err := net.SplitHostPort(invite.Source()); err == nil {
		host = splitHost
		if parsed, convErr := strconv.Atoi(portStr); convErr == nil && parsed > 0 {
			port = parsed
		}
	}
	if host == "" {
		return sip.Uri{}, false
	}
	user := ""
	if from := invite.From(); from != nil {
		user = from.Address.User
	}
	if user == "" {
		return sip.Uri{}, false
	}
	return sip.Uri{Scheme: "sip", User: user, Host: host, Port: port}, true
}

func parseSIPContactURI(value string) (sip.Uri, bool) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "<") {
		end := strings.IndexByte(value, '>')
		if end <= 1 {
			return sip.Uri{}, false
		}
		value = value[1:end]
	} else if end := strings.IndexByte(value, ';'); end >= 0 {
		value = value[:end]
	}
	var uri sip.Uri
	if err := sip.ParseUri(strings.TrimSpace(value), &uri); err != nil || uri.Host == "" {
		return sip.Uri{}, false
	}
	if uri.Scheme == "" {
		uri.Scheme = "sip"
	}
	if uri.Port <= 0 {
		uri.Port = 5060
	}
	return uri, true
}

// buildBYE creates an in-dialog BYE request in the UAS direction: From carries
// the tag LiveForge added to the 200 OK To header and To carries the remote
// tag from the INVITE From header.
func (d *uasDialog) buildBYE() *sip.Request {
	if d == nil || d.invite == nil || d.response == nil || d.remoteURI.Host == "" {
		return nil
	}
	to := d.response.To()
	from := d.invite.From()
	if to == nil || from == nil {
		return nil
	}
	req := sip.NewRequest(sip.BYE, d.remoteURI)
	req.SipVersion = d.invite.SipVersion
	localFrom := to.AsFrom()
	req.AppendHeader(&localFrom)
	remoteTo := from.AsTo()
	req.AppendHeader(&remoteTo)
	if callID := d.invite.CallID(); callID != nil {
		req.AppendHeader(sip.HeaderClone(callID))
	}
	seqNo := uint32(1)
	if cseq := d.invite.CSeq(); cseq != nil {
		seqNo = cseq.SeqNo + 1
	}
	req.AppendHeader(&sip.CSeqHeader{SeqNo: seqNo, MethodName: sip.BYE})
	if d.transport != "" {
		req.SetTransport(d.transport)
	}
	return req
}

// ensureResponseToTag gives a 200 OK a local To tag when the response builder
// did not copy one from the request (incoming INVITEs normally carry none).
func ensureResponseToTag(response *sip.Response) string {
	if response == nil {
		return ""
	}
	to := response.To()
	if to == nil {
		return ""
	}
	if tag, ok := to.Params.Get("tag"); ok && tag != "" {
		return tag
	}
	tag := generateTag()
	to.Params.Add("tag", tag)
	return tag
}
