package gb28181

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/portalloc"
	"github.com/im-pingo/liveforge/pkg/sdp"
	pionrtp "github.com/pion/rtp/v2"
)

const (
	broadcastTestDeviceID  = "device-1"
	broadcastTestChannelID = "channel-1"
)

type broadcastResult struct {
	result core.VoiceBroadcastResult
	err    error
}

type broadcastHarness struct {
	manager  *broadcastManager
	sip      *recordingSIPService
	handler  *handler
	registry *DeviceRegistry
	ports    *portalloc.PortAllocator
}

func newBroadcastTestRegistry(t *testing.T) *DeviceRegistry {
	t.Helper()
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	registry.Register(broadcastTestDeviceID, "127.0.0.1:5060", "udp")
	registry.UpdateChannels(broadcastTestDeviceID, map[string]*Channel{
		broadcastTestChannelID: {ChannelID: broadcastTestChannelID, Name: "Gate", Status: "ON"},
	})
	return registry
}

func newBroadcastHarness(t *testing.T, configure func(*config.GB28181VoiceBroadcastConfig)) *broadcastHarness {
	t.Helper()
	sipSvc := newRecordingSIPService()
	registry := newBroadcastTestRegistry(t)
	portRange := freeGBLabRTPPortRange(t, 4)
	ports, err := portalloc.New(portRange[0], portRange[1])
	if err != nil {
		t.Fatalf("port allocator: %v", err)
	}
	cfg := config.GB28181VoiceBroadcastConfig{
		Enabled:          true,
		InviteTimeout:    2 * time.Second,
		MaxTextLength:    500,
		MaxAudioDuration: time.Minute,
		Codec:            "pcma",
	}
	if configure != nil {
		configure(&cfg)
	}
	manager := newBroadcastManager(cfg, sipSvc, registry, ports, "gb28181")
	t.Cleanup(manager.Close)
	return &broadcastHarness{
		manager:  manager,
		sip:      sipSvc,
		handler:  &handler{broadcast: manager},
		registry: registry,
		ports:    ports,
	}
}

func startAsyncBroadcast(ctx context.Context, bm *broadcastManager, req core.VoiceBroadcastRequest) <-chan broadcastResult {
	ch := make(chan broadcastResult, 1)
	go func() {
		result, err := bm.Broadcast(ctx, req)
		ch <- broadcastResult{result: result, err: err}
	}()
	return ch
}

func awaitBroadcast(t *testing.T, ch <-chan broadcastResult, timeout time.Duration) broadcastResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(timeout):
		t.Fatal("timed out waiting for voice broadcast result")
		return broadcastResult{}
	}
}

func newDeviceAudioListener(t *testing.T) (*net.UDPConn, *net.UDPAddr) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatalf("listen device audio port: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, conn.LocalAddr().(*net.UDPAddr)
}

func readBroadcastRTP(t *testing.T, conn *net.UDPConn, count int, timeout time.Duration) []*pionrtp.Packet {
	t.Helper()
	packets := make([]*pionrtp.Packet, 0, count)
	buf := make([]byte, 2048)
	deadline := time.Now().Add(timeout)
	for len(packets) < count {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatalf("set RTP read deadline: %v", err)
		}
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("read RTP packet %d/%d: %v", len(packets)+1, count, err)
		}
		pkt := &pionrtp.Packet{}
		if err := pkt.Unmarshal(append([]byte(nil), buf[:n]...)); err != nil {
			t.Fatalf("unmarshal RTP packet: %v", err)
		}
		packets = append(packets, pkt)
	}
	return packets
}

func deviceAudioSDP(remoteIP string, remotePort int, formats ...int) string {
	if len(formats) == 0 {
		formats = []int{8}
	}
	payloads := make([]string, len(formats))
	for i, pt := range formats {
		payloads[i] = strconv.Itoa(pt)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "v=0\r\no=- 1 1 IN IP4 %s\r\ns=Device\r\nc=IN IP4 %s\r\nt=0 0\r\n", remoteIP, remoteIP)
	fmt.Fprintf(&b, "m=audio %d RTP/AVP %s\r\na=recvonly\r\n", remotePort, strings.Join(payloads, " "))
	for _, pt := range formats {
		switch pt {
		case 8:
			b.WriteString("a=rtpmap:8 PCMA/8000\r\n")
		case 0:
			b.WriteString("a=rtpmap:0 PCMU/8000\r\n")
		}
	}
	return b.String()
}

func newBroadcastDeviceInvite(deviceID, channelID, callID, subject, body string) *sip.Request {
	uri := sip.Uri{Scheme: "sip", User: channelID, Host: "127.0.0.1", Port: 5060}
	req := sip.NewRequest(sip.INVITE, uri)
	req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bK-"+callID))
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@127.0.0.1>;tag=devtag-%s", deviceID, callID)))
	req.AppendHeader(sip.NewHeader("To", fmt.Sprintf("<sip:%s@127.0.0.1>", channelID)))
	req.AppendHeader(sip.NewHeader("Call-ID", callID))
	req.AppendHeader(sip.NewHeader("CSeq", "1 INVITE"))
	if subject != "" {
		req.AppendHeader(sip.NewHeader("Subject", subject))
	}
	req.AppendHeader(sip.NewHeader("Contact", fmt.Sprintf("<sip:%s@127.0.0.1:5060>", deviceID)))
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody([]byte(body))
	req.SetSource("127.0.0.1:5060")
	return req
}

func waitForSIPRequest(t *testing.T, sipSvc *recordingSIPService, method sip.RequestMethod, match func(*sip.Request) bool) *sip.Request {
	t.Helper()
	var found *sip.Request
	waitForCondition(t, 3*time.Second, fmt.Sprintf("SIP %s request", method), func() bool {
		for _, req := range sipSvc.requestsByMethod(method) {
			if match == nil || match(req) {
				found = req
				return true
			}
		}
		return false
	})
	return found
}

func broadcastTestSubject(channelID string) string {
	return fmt.Sprintf("%s:0,%s:0", channelID, "34020000002000000001")
}

func testBroadcastSamples(count int) []int16 {
	samples := make([]int16, count)
	for i := range samples {
		samples[i] = int16((i%100)*300 - 15000)
	}
	return samples
}

func TestBroadcastStreamsG711ToDevice(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	listener, listenerAddr := newDeviceAudioListener(t)
	samples := testBroadcastSamples(2 * broadcastFrameSamples)

	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Text:        "fire alarm",
		Audio:       rawPCM16(samples),
		ContentType: "audio/l16",
	})

	notify := waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)
	var notifyBody BroadcastNotify
	if err := xml.Unmarshal(notify.Body(), &notifyBody); err != nil {
		t.Fatalf("decode broadcast notify: %v", err)
	}
	if notifyBody.CmdType != "Broadcast" || notifyBody.SN != 1 || notifyBody.SourceID != h.sip.ServerID() || notifyBody.TargetID != broadcastTestChannelID {
		t.Fatalf("broadcast notify body = %+v", notifyBody)
	}
	if notify.Recipient.User != broadcastTestChannelID || notify.Recipient.Host != "127.0.0.1" || notify.Recipient.Port != 5060 {
		t.Fatalf("broadcast notify recipient = %+v", notify.Recipient)
	}
	if to := notify.To(); to == nil || to.Address.User != broadcastTestChannelID {
		t.Fatalf("broadcast notify To = %v", notify.To())
	}
	if from := notify.From(); from == nil || from.Address.User != h.sip.ServerID() {
		t.Fatalf("broadcast notify From = %v", notify.From())
	}
	if contentType := notify.GetHeader("Content-Type"); contentType == nil || contentType.Value() != "Application/MANSCDP+xml" {
		t.Fatalf("broadcast notify Content-Type = %v", contentType)
	}

	pending := h.manager.List()
	if len(pending) != 1 {
		t.Fatalf("pending broadcasts = %+v, want one", pending)
	}
	if pending[0].State != "inviting" || pending[0].ChannelID != broadcastTestChannelID || pending[0].DeviceID != broadcastTestDeviceID ||
		pending[0].Codec != "pcma" || pending[0].AudioBytes != 2*broadcastFrameBytes || pending[0].DurationMS != 40 || pending[0].Text != "fire alarm" {
		t.Fatalf("pending snapshot = %+v", pending[0])
	}

	callID := "call-broadcast-1"
	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, callID,
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 200 {
		t.Fatalf("audio INVITE answer = %v, want 200 OK", answer)
	}
	answerBody := string(answer.Body())
	for _, want := range []string{"a=sendonly", "a=rtpmap:8 PCMA/8000", "a=ssrc:"} {
		if !strings.Contains(answerBody, want) {
			t.Fatalf("answer SDP missing %q:\n%s", want, answerBody)
		}
	}
	answerOffer, err := sdp.Parse(answer.Body())
	if err != nil {
		t.Fatalf("parse answer SDP: %v", err)
	}
	answerMedia := findAudioMedia(answerOffer)
	if answerMedia == nil || answerMedia.Port <= 0 || answerMedia.Proto != "RTP/AVP" || answerMedia.Direction() != "sendonly" {
		t.Fatalf("answer media = %+v", answerMedia)
	}
	if len(answerMedia.Formats) != 1 || answerMedia.Formats[0] != 8 {
		t.Fatalf("answer formats = %v, want [8]", answerMedia.Formats)
	}

	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if call.err != nil {
		t.Fatalf("broadcast error: %v", call.err)
	}
	res := call.result
	if res.ID != callID || res.ChannelID != broadcastTestChannelID || res.DeviceID != broadcastTestDeviceID ||
		res.Codec != "pcma" || res.AudioBytes != 2*broadcastFrameBytes || res.DurationMS != 40 ||
		res.State != "streaming" || res.Text != "fire alarm" {
		t.Fatalf("broadcast result = %+v", res)
	}

	packets := readBroadcastRTP(t, listener, 2, 3*time.Second)
	expected := encodeBroadcastG711(samples, broadcastCodecPCMA())
	for i, pkt := range packets {
		if pkt.Version != 2 || pkt.PayloadType != 8 || pkt.SSRC == 0 {
			t.Fatalf("packet %d header = %+v", i, pkt.Header)
		}
		if pkt.SequenceNumber != uint16(i) {
			t.Fatalf("packet %d sequence = %d, want %d", i, pkt.SequenceNumber, i)
		}
		if pkt.Timestamp != uint32(i*broadcastFrameSamples) {
			t.Fatalf("packet %d timestamp = %d, want %d", i, pkt.Timestamp, i*broadcastFrameSamples)
		}
		if pkt.Marker != (i == 0) {
			t.Fatalf("packet %d marker = %v, want %v", i, pkt.Marker, i == 0)
		}
		if !bytes.Equal(pkt.Payload, expected[i*broadcastFrameBytes:(i+1)*broadcastFrameBytes]) {
			t.Fatalf("packet %d payload mismatch", i)
		}
	}
	if packets[0].SSRC != packets[1].SSRC {
		t.Fatalf("SSRC changed between packets: %d vs %d", packets[0].SSRC, packets[1].SSRC)
	}

	bye := waitForSIPRequest(t, h.sip, sip.BYE, nil)
	waitForCondition(t, 3*time.Second, "broadcast session cleanup", func() bool {
		return len(h.manager.List()) == 0
	})
	if got := h.manager.completed.Load(); got != 1 {
		t.Fatalf("completed broadcasts = %d, want 1", got)
	}
	if got := h.manager.started.Load(); got != 1 {
		t.Fatalf("started broadcasts = %d, want 1", got)
	}
	if bye.CallID() == nil || bye.CallID().Value() != callID {
		t.Fatalf("BYE Call-ID = %v, want %s", bye.CallID(), callID)
	}
	if bye.Recipient.User != broadcastTestDeviceID || bye.Recipient.Host != "127.0.0.1" || bye.Recipient.Port != 5060 {
		t.Fatalf("BYE recipient = %+v", bye.Recipient)
	}
	fromTag, _ := bye.From().Params.Get("tag")
	answerToTag, _ := answer.To().Params.Get("tag")
	if fromTag == "" || fromTag != answerToTag {
		t.Fatalf("BYE From tag = %q, want answer To tag %q", fromTag, answerToTag)
	}
	inviteFromTag, _ := invite.From().Params.Get("tag")
	toTag, _ := bye.To().Params.Get("tag")
	if toTag != inviteFromTag {
		t.Fatalf("BYE To tag = %q, want invite From tag %q", toTag, inviteFromTag)
	}
	if cseq := bye.CSeq(); cseq == nil || cseq.MethodName != sip.BYE || cseq.SeqNo != 2 {
		t.Fatalf("BYE CSeq = %v", bye.CSeq())
	}
	assertGBLabPortFree(t, fmt.Sprintf("127.0.0.1:%d", answerMedia.Port))
	assertGBLabPortFree(t, fmt.Sprintf("127.0.0.1:%d", answerMedia.Port+1))
}

func TestBroadcastTimesOutWithoutInvite(t *testing.T) {
	h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) {
		cfg.InviteTimeout = 50 * time.Millisecond
	})
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(160)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if !errors.Is(call.err, ErrVoiceBroadcastTimeout) {
		t.Fatalf("broadcast error = %v, want timeout", call.err)
	}
	if got := h.manager.failed.Load(); got != 1 {
		t.Fatalf("failed broadcasts = %d, want 1", got)
	}
	if list := h.manager.List(); len(list) != 0 {
		t.Fatalf("broadcasts after timeout = %+v, want none", list)
	}

	// A late audio INVITE no longer matches a pending broadcast and must stay
	// available for the SIP gateway handler.
	_, listenerAddr := newDeviceAudioListener(t)
	late := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-late",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(late, tx)
	if answer := tx.lastResponse(); answer != nil {
		t.Fatalf("late audio INVITE was claimed with %d %s", answer.StatusCode, answer.Reason)
	}
}

func TestBroadcastRejectsUnsupportedAudioOffer(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(160)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	_, listenerAddr := newDeviceAudioListener(t)
	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-opus",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 111),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 488 {
		t.Fatalf("opus audio INVITE answer = %v, want 488", answer)
	}
	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if !errors.Is(call.err, ErrVoiceBroadcastRejected) {
		t.Fatalf("broadcast error = %v, want rejected", call.err)
	}
	if got := h.manager.failed.Load(); got != 1 {
		t.Fatalf("failed broadcasts = %d, want 1", got)
	}
	if list := h.manager.List(); len(list) != 0 {
		t.Fatalf("broadcasts after rejection = %+v, want none", list)
	}
	if byes := h.sip.requestsByMethod(sip.BYE); len(byes) != 0 {
		t.Fatalf("rejected broadcast sent %d BYE requests", len(byes))
	}
}

func TestBroadcastRejectsOfferWithoutMediaAddress(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(160)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-noaddr",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("0.0.0.0", 41000, 8),
	)
	invite.SetSource("unresolvable-source")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 488 {
		t.Fatalf("address-less audio INVITE answer = %v, want 488", answer)
	}
	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if !errors.Is(call.err, ErrVoiceBroadcastRejected) {
		t.Fatalf("broadcast error = %v, want rejected", call.err)
	}
}

func TestBroadcastPortAllocationFailure(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	var held []*portalloc.BoundUDPPair
	t.Cleanup(func() {
		for _, pair := range held {
			closeBoundUDPPair(pair)
			h.ports.Free(pair.RTPPort, pair.RTCPPort)
		}
	})
	for {
		pair, err := h.ports.AllocateBoundUDPPair("udp4", net.ParseIP("127.0.0.1"))
		if err != nil {
			break
		}
		held = append(held, pair)
	}
	if len(held) == 0 {
		t.Fatal("expected the test port range to hold at least one pair")
	}

	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(160)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	_, listenerAddr := newDeviceAudioListener(t)
	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-noports",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 500 {
		t.Fatalf("audio INVITE answer without ports = %v, want 500", answer)
	}
	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if call.err == nil || !strings.Contains(call.err.Error(), "allocate voice broadcast ports") {
		t.Fatalf("broadcast error = %v, want port allocation failure", call.err)
	}
}

func TestBroadcastStopCancelsPending(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(160)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)
	if !h.manager.Stop(broadcastTestChannelID) {
		t.Fatal("Stop pending broadcast = false, want true")
	}
	if h.manager.Stop(broadcastTestChannelID) {
		t.Fatal("second Stop = true, want false")
	}
	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if !errors.Is(call.err, ErrVoiceBroadcastCanceled) {
		t.Fatalf("broadcast error = %v, want canceled", call.err)
	}
	if list := h.manager.List(); len(list) != 0 {
		t.Fatalf("broadcasts after stop = %+v, want none", list)
	}
}

func TestBroadcastStopTerminatesActiveSession(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	listener, listenerAddr := newDeviceAudioListener(t)
	samples := testBroadcastSamples(8000) // one second of audio keeps the session streaming
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(samples),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	callID := "call-broadcast-stop"
	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, callID,
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if answer := tx.lastResponse(); answer == nil || answer.StatusCode != 200 {
		t.Fatalf("audio INVITE answer = %v, want 200", answer)
	}
	if call := awaitBroadcast(t, resultCh, 3*time.Second); call.err != nil {
		t.Fatalf("broadcast error: %v", call.err)
	}
	readBroadcastRTP(t, listener, 1, 3*time.Second)

	waitForCondition(t, 2*time.Second, "streaming broadcast snapshot", func() bool {
		list := h.manager.List()
		return len(list) == 1 && list[0].ID == callID && list[0].State == "streaming" && list[0].FramesSent > 0
	})
	list := h.manager.List()
	if list[0].ChannelID != broadcastTestChannelID || list[0].DeviceID != broadcastTestDeviceID {
		t.Fatalf("streaming snapshot = %+v", list[0])
	}

	if !h.manager.Stop(broadcastTestChannelID) {
		t.Fatal("Stop active broadcast = false, want true")
	}
	bye := waitForSIPRequest(t, h.sip, sip.BYE, nil)
	if bye.CallID() == nil || bye.CallID().Value() != callID {
		t.Fatalf("BYE Call-ID = %v, want %s", bye.CallID(), callID)
	}
	waitForCondition(t, 3*time.Second, "stopped broadcast cleanup", func() bool {
		return len(h.manager.List()) == 0
	})
	if got := h.manager.completed.Load(); got != 0 {
		t.Fatalf("completed broadcasts = %d, want 0 for a stopped broadcast", got)
	}
	if got := h.manager.failed.Load(); got != 0 {
		t.Fatalf("failed broadcasts = %d, want 0 for a stopped broadcast", got)
	}
}

func TestBroadcastDeviceByeEndsSession(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	listener, listenerAddr := newDeviceAudioListener(t)
	samples := testBroadcastSamples(8000)
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(samples),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	callID := "call-broadcast-bye"
	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, callID,
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 200 {
		t.Fatalf("audio INVITE answer = %v, want 200", answer)
	}
	if call := awaitBroadcast(t, resultCh, 3*time.Second); call.err != nil {
		t.Fatalf("broadcast error: %v", call.err)
	}
	readBroadcastRTP(t, listener, 1, 3*time.Second)

	bye := newGBLabDialogRequest(sip.BYE, invite, answer, 2)
	byeTx := &captureServerTransaction{}
	h.handler.handleBye(bye, byeTx)
	if resp := byeTx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("BYE response = %v, want 200", resp)
	}
	waitForCondition(t, 3*time.Second, "broadcast cleanup after device BYE", func() bool {
		return len(h.manager.List()) == 0
	})
	if byes := h.sip.requestsByMethod(sip.BYE); len(byes) != 0 {
		t.Fatalf("device-ended broadcast sent %d BYE requests back", len(byes))
	}
	if got := h.manager.completed.Load(); got != 0 {
		t.Fatalf("completed broadcasts = %d, want 0", got)
	}
	if got := h.manager.failed.Load(); got != 0 {
		t.Fatalf("failed broadcasts = %d, want 0", got)
	}
}

func TestBroadcastCloseTerminatesActiveSession(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	listener, listenerAddr := newDeviceAudioListener(t)
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(8000)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)
	callID := "call-broadcast-close"
	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, callID,
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if answer := tx.lastResponse(); answer == nil || answer.StatusCode != 200 {
		t.Fatalf("audio INVITE answer = %v, want 200", answer)
	}
	if call := awaitBroadcast(t, resultCh, 3*time.Second); call.err != nil {
		t.Fatalf("broadcast error: %v", call.err)
	}
	readBroadcastRTP(t, listener, 1, 3*time.Second)

	h.manager.Close()
	if list := h.manager.List(); len(list) != 0 {
		t.Fatalf("broadcasts after Close = %+v, want none", list)
	}
	bye := waitForSIPRequest(t, h.sip, sip.BYE, nil)
	if bye.CallID() == nil || bye.CallID().Value() != callID {
		t.Fatalf("BYE Call-ID = %v, want %s", bye.CallID(), callID)
	}
}

func TestBroadcastReplacesActiveSession(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	listener1, listenerAddr1 := newDeviceAudioListener(t)
	listener2, listenerAddr2 := newDeviceAudioListener(t)

	resultCh1 := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(8000)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)
	invite1 := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-broadcast-old",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr1.Port, 8),
	)
	tx1 := &captureServerTransaction{}
	h.handler.handleInvite(invite1, tx1)
	if answer := tx1.lastResponse(); answer == nil || answer.StatusCode != 200 {
		t.Fatalf("first audio INVITE answer = %v, want 200", answer)
	}
	if call := awaitBroadcast(t, resultCh1, 3*time.Second); call.err != nil {
		t.Fatalf("first broadcast error: %v", call.err)
	}
	readBroadcastRTP(t, listener1, 1, 3*time.Second)

	resultCh2 := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(2 * broadcastFrameSamples)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, func(req *sip.Request) bool {
		return strings.Contains(string(req.Body()), "<SN>2</SN>")
	})

	oldBye := waitForSIPRequest(t, h.sip, sip.BYE, func(req *sip.Request) bool {
		return req.CallID() != nil && req.CallID().Value() == "call-broadcast-old"
	})
	if oldBye == nil {
		t.Fatal("replaced broadcast did not send BYE for the old dialog")
	}

	invite2 := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-broadcast-new",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr2.Port, 8),
	)
	tx2 := &captureServerTransaction{}
	h.handler.handleInvite(invite2, tx2)
	if answer := tx2.lastResponse(); answer == nil || answer.StatusCode != 200 {
		t.Fatalf("second audio INVITE answer = %v, want 200", answer)
	}
	call2 := awaitBroadcast(t, resultCh2, 3*time.Second)
	if call2.err != nil {
		t.Fatalf("second broadcast error: %v", call2.err)
	}
	if call2.result.ID != "call-broadcast-new" {
		t.Fatalf("second broadcast result = %+v", call2.result)
	}
	readBroadcastRTP(t, listener2, 2, 3*time.Second)

	waitForSIPRequest(t, h.sip, sip.BYE, func(req *sip.Request) bool {
		return req.CallID() != nil && req.CallID().Value() == "call-broadcast-new"
	})
	waitForCondition(t, 3*time.Second, "replacement broadcast cleanup", func() bool {
		return len(h.manager.List()) == 0
	})
	if got := h.manager.completed.Load(); got != 1 {
		t.Fatalf("completed broadcasts = %d, want 1", got)
	}
	if byes := h.sip.requestsByMethod(sip.BYE); len(byes) != 2 {
		t.Fatalf("BYE requests = %d, want 2 (old and new dialogs)", len(byes))
	}
}

func TestBroadcastSpoofedInviteIsNotClaimed(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(testBroadcastSamples(160)),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	_, listenerAddr := newDeviceAudioListener(t)
	// To matches the pending channel but the dialog comes from a different
	// device and source address, so it must not be claimed.
	spoof := newBroadcastDeviceInvite(
		"other-device", broadcastTestChannelID, "call-spoof",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	spoof.SetSource("10.9.8.7:5060")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(spoof, tx)
	if answer := tx.lastResponse(); answer != nil {
		t.Fatalf("spoofed audio INVITE was claimed with %d %s", answer.StatusCode, answer.Reason)
	}

	unknown := newBroadcastDeviceInvite(
		broadcastTestDeviceID, "other-channel", "call-unknown",
		fmt.Sprintf("other-channel:0,%s:0", h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx = &captureServerTransaction{}
	h.handler.handleInvite(unknown, tx)
	if answer := tx.lastResponse(); answer != nil {
		t.Fatalf("unknown-channel audio INVITE was claimed with %d %s", answer.StatusCode, answer.Reason)
	}

	if !h.manager.Stop(broadcastTestChannelID) {
		t.Fatal("Stop pending broadcast = false, want true")
	}
	if call := awaitBroadcast(t, resultCh, 3*time.Second); !errors.Is(call.err, ErrVoiceBroadcastCanceled) {
		t.Fatalf("broadcast error = %v, want canceled", call.err)
	}
}

func TestBroadcastAudioInviteWithoutPendingIsNotClaimed(t *testing.T) {
	h := newBroadcastHarness(t, nil)
	_, listenerAddr := newDeviceAudioListener(t)
	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-unmatched",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	if h.manager.handleInvite(invite, &captureServerTransaction{}) {
		t.Fatal("audio INVITE without a pending broadcast was claimed")
	}
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if answer := tx.lastResponse(); answer != nil {
		t.Fatalf("unmatched audio INVITE produced %d %s", answer.StatusCode, answer.Reason)
	}

	disabled := newBroadcastManager(config.GB28181VoiceBroadcastConfig{Enabled: false}, h.sip, h.registry, h.ports, "gb28181")
	if disabled.handleInvite(invite, &captureServerTransaction{}) {
		t.Fatal("disabled broadcast manager claimed an audio INVITE")
	}
	if _, err := disabled.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID, Text: "hi"}); !errors.Is(err, ErrVoiceBroadcastDisabled) {
		t.Fatalf("disabled Broadcast error = %v, want ErrVoiceBroadcastDisabled", err)
	}
}

func TestBroadcastRequestValidation(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) { cfg.Enabled = false })
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID, Audio: rawPCM16([]int16{1, 2})})
		if !errors.Is(err, ErrVoiceBroadcastDisabled) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastDisabled", err)
		}
	})
	t.Run("unknown-channel", func(t *testing.T) {
		h := newBroadcastHarness(t, nil)
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: "missing", Audio: rawPCM16([]int16{1, 2})})
		if !errors.Is(err, ErrVoiceBroadcastChannelNotFound) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastChannelNotFound", err)
		}
	})
	t.Run("no-target", func(t *testing.T) {
		h := newBroadcastHarness(t, nil)
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{Audio: rawPCM16([]int16{1, 2})})
		if !errors.Is(err, ErrVoiceBroadcastInvalid) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastInvalid", err)
		}
	})
	t.Run("empty-text-and-audio", func(t *testing.T) {
		h := newBroadcastHarness(t, nil)
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID})
		if !errors.Is(err, ErrVoiceBroadcastInvalid) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastInvalid", err)
		}
	})
	t.Run("text-too-long", func(t *testing.T) {
		h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) { cfg.MaxTextLength = 4 })
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID, Text: "12345"})
		if !errors.Is(err, ErrVoiceBroadcastInvalid) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastInvalid", err)
		}
	})
	t.Run("unsupported-codec", func(t *testing.T) {
		h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) { cfg.Codec = "opus" })
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID, Audio: rawPCM16([]int16{1, 2})})
		if !errors.Is(err, ErrVoiceBroadcastInvalid) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastInvalid", err)
		}
	})
	t.Run("unsupported-audio-type", func(t *testing.T) {
		h := newBroadcastHarness(t, nil)
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{
			ChannelID: broadcastTestChannelID, Audio: []byte("ID3-mp3"), ContentType: "audio/mpeg",
		})
		if !errors.Is(err, ErrVoiceBroadcastUnsupportedAudio) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastUnsupportedAudio", err)
		}
	})
	t.Run("missing-tts-url", func(t *testing.T) {
		h := newBroadcastHarness(t, nil)
		_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID, Text: "hello"})
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) {
			t.Fatalf("error = %v, want ErrVoiceBroadcastTTSFailed", err)
		}
	})
	t.Run("validation-errors-send-no-notify", func(t *testing.T) {
		h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) { cfg.MaxTextLength = 4 })
		_, _ = h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID, Text: "12345"})
		_, _ = h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID, Audio: []byte("ID3"), ContentType: "audio/mpeg"})
		if requests := h.sip.snapshotRequests(); len(requests) != 0 {
			t.Fatalf("invalid broadcasts sent %d SIP requests, want 0", len(requests))
		}
	})
	t.Run("max-audio-duration-truncates", func(t *testing.T) {
		h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) {
			cfg.MaxAudioDuration = 20 * time.Millisecond
		})
		pcm, err := h.manager.buildAudio(context.Background(), core.VoiceBroadcastRequest{
			Audio: rawPCM16(testBroadcastSamples(4 * broadcastFrameSamples)), ContentType: "audio/l16",
		})
		if err != nil {
			t.Fatalf("buildAudio: %v", err)
		}
		if len(pcm) != broadcastFrameSamples {
			t.Fatalf("truncated samples = %d, want %d", len(pcm), broadcastFrameSamples)
		}
	})
}

func TestBroadcastResolveTarget(t *testing.T) {
	h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) { cfg.Enabled = true })
	h.registry.Register("device-2", "127.0.0.1:5061", "udp")
	h.registry.UpdateChannels("device-2", map[string]*Channel{
		"channel-b": {ChannelID: "channel-b"},
		"channel-a": {ChannelID: "channel-a"},
	})
	h.registry.Register("device-3", "127.0.0.1:5062", "udp")

	cases := []struct {
		name        string
		req         core.VoiceBroadcastRequest
		wantChannel string
		wantDevice  string
		wantErr     error
	}{
		{name: "channel-id", req: core.VoiceBroadcastRequest{ChannelID: broadcastTestChannelID}, wantChannel: broadcastTestChannelID, wantDevice: broadcastTestDeviceID},
		{name: "stream-key-prefixed", req: core.VoiceBroadcastRequest{StreamKey: "gb28181/" + broadcastTestChannelID}, wantChannel: broadcastTestChannelID, wantDevice: broadcastTestDeviceID},
		{name: "stream-key-last-segment", req: core.VoiceBroadcastRequest{StreamKey: "custom/" + broadcastTestChannelID}, wantChannel: broadcastTestChannelID, wantDevice: broadcastTestDeviceID},
		{name: "stream-key-falls-back-to-device", req: core.VoiceBroadcastRequest{StreamKey: "custom/live", DeviceID: "device-2"}, wantChannel: "channel-a", wantDevice: "device-2"},
		{name: "stream-key-unresolved-without-device", req: core.VoiceBroadcastRequest{StreamKey: "custom/live"}, wantErr: ErrVoiceBroadcastChannelNotFound},
		{name: "device-id-first-sorted-channel", req: core.VoiceBroadcastRequest{DeviceID: "device-2"}, wantChannel: "channel-a", wantDevice: "device-2"},
		{name: "device-without-channels", req: core.VoiceBroadcastRequest{DeviceID: "device-3"}, wantErr: ErrVoiceBroadcastChannelNotFound},
		{name: "unknown-device", req: core.VoiceBroadcastRequest{DeviceID: "missing"}, wantErr: ErrVoiceBroadcastChannelNotFound},
		{name: "empty", req: core.VoiceBroadcastRequest{}, wantErr: ErrVoiceBroadcastInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			channelID, device, err := h.manager.resolveTarget(tc.req)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveTarget: %v", err)
			}
			if channelID != tc.wantChannel || device == nil || device.DeviceID != tc.wantDevice {
				t.Fatalf("resolveTarget = %q %+v, want %q %q", channelID, device, tc.wantChannel, tc.wantDevice)
			}
		})
	}
}

func TestBroadcastTextUsesTTS(t *testing.T) {
	samples := testBroadcastSamples(2 * broadcastFrameSamples)
	wav := buildTestWAV(samples, broadcastSampleRate, 1)
	var (
		gotInput string
		gotAuth  string
		gotBody  map[string]string
	)
	ttsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		raw, _ := http.NewRequest(http.MethodGet, r.URL.String(), nil)
		_ = raw
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		_ = json.Unmarshal(body, &gotBody)
		gotInput = r.URL.Path
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav)
	}))
	defer ttsServer.Close()

	h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) {
		cfg.TTSURL = ttsServer.URL + "/v1/audio/speech"
		cfg.TTSToken = "tts-token"
		cfg.TTSModel = "tts-1"
		cfg.TTSVoice = "alloy"
	})
	listener, listenerAddr := newDeviceAudioListener(t)

	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID: broadcastTestChannelID,
		Text:      "Alarm at the front gate",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)
	if gotBody["input"] != "Alarm at the front gate" || gotBody["response_format"] != "wav" || gotBody["model"] != "tts-1" || gotBody["voice"] != "alloy" {
		t.Fatalf("TTS request body = %+v", gotBody)
	}
	if gotAuth != "Bearer tts-token" {
		t.Fatalf("TTS Authorization = %q", gotAuth)
	}
	if gotInput != "/v1/audio/speech" {
		t.Fatalf("TTS path = %q", gotInput)
	}

	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-broadcast-tts",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if answer := tx.lastResponse(); answer == nil || answer.StatusCode != 200 {
		t.Fatalf("audio INVITE answer = %v, want 200", answer)
	}
	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if call.err != nil {
		t.Fatalf("broadcast error: %v", call.err)
	}
	if call.result.AudioBytes != 2*broadcastFrameBytes || call.result.DurationMS != 40 || call.result.Text != "Alarm at the front gate" {
		t.Fatalf("broadcast result = %+v", call.result)
	}
	packets := readBroadcastRTP(t, listener, 2, 3*time.Second)
	expected := encodeBroadcastG711(samples, broadcastCodecPCMA())
	if !bytes.Equal(packets[0].Payload, expected[:broadcastFrameBytes]) || !bytes.Equal(packets[1].Payload, expected[broadcastFrameBytes:]) {
		t.Fatal("RTP payloads do not match TTS audio")
	}
	waitForSIPRequest(t, h.sip, sip.BYE, nil)
	waitForCondition(t, 3*time.Second, "TTS broadcast cleanup", func() bool {
		return len(h.manager.List()) == 0
	})
}

func TestBroadcastTTSFailureSkipsNotify(t *testing.T) {
	ttsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "synthesis unavailable", http.StatusBadGateway)
	}))
	defer ttsServer.Close()
	h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) {
		cfg.TTSURL = ttsServer.URL
	})
	_, err := h.manager.Broadcast(context.Background(), core.VoiceBroadcastRequest{
		ChannelID: broadcastTestChannelID,
		Text:      "hello",
	})
	if !errors.Is(err, ErrVoiceBroadcastTTSFailed) {
		t.Fatalf("broadcast error = %v, want ErrVoiceBroadcastTTSFailed", err)
	}
	if requests := h.sip.snapshotRequests(); len(requests) != 0 {
		t.Fatalf("TTS failure sent %d SIP requests, want 0", len(requests))
	}
	if list := h.manager.List(); len(list) != 0 {
		t.Fatalf("TTS failure left broadcasts = %+v", list)
	}
}

func TestBroadcastPCMUCodec(t *testing.T) {
	h := newBroadcastHarness(t, func(cfg *config.GB28181VoiceBroadcastConfig) {
		cfg.Codec = "pcmu"
	})
	listener, listenerAddr := newDeviceAudioListener(t)
	samples := make([]int16, 2*broadcastFrameSamples) // silence
	resultCh := startAsyncBroadcast(context.Background(), h.manager, core.VoiceBroadcastRequest{
		ChannelID:   broadcastTestChannelID,
		Audio:       rawPCM16(samples),
		ContentType: "audio/l16",
	})
	waitForSIPRequest(t, h.sip, sip.MESSAGE, nil)

	invite := newBroadcastDeviceInvite(
		broadcastTestDeviceID, broadcastTestChannelID, "call-broadcast-pcmu",
		fmt.Sprintf("%s:0,%s:0", broadcastTestChannelID, h.sip.ServerID()),
		deviceAudioSDP("127.0.0.1", listenerAddr.Port, 0, 8),
	)
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 200 {
		t.Fatalf("audio INVITE answer = %v, want 200", answer)
	}
	answerBody := string(answer.Body())
	for _, want := range []string{"m=audio ", "RTP/AVP 0\r\n", "a=rtpmap:0 PCMU/8000"} {
		if !strings.Contains(answerBody, want) {
			t.Fatalf("answer SDP missing %q:\n%s", want, answerBody)
		}
	}
	if strings.Contains(answerBody, "PCMA") {
		t.Fatalf("PCMU answer must not offer PCMA:\n%s", answerBody)
	}
	call := awaitBroadcast(t, resultCh, 3*time.Second)
	if call.err != nil {
		t.Fatalf("broadcast error: %v", call.err)
	}
	if call.result.Codec != "pcmu" {
		t.Fatalf("broadcast codec = %q, want pcmu", call.result.Codec)
	}
	packets := readBroadcastRTP(t, listener, 2, 3*time.Second)
	expected := encodeBroadcastG711(samples, broadcastCodecPCMU())
	for i, pkt := range packets {
		if pkt.PayloadType != 0 {
			t.Fatalf("packet %d payload type = %d, want 0", i, pkt.PayloadType)
		}
		if !bytes.Equal(pkt.Payload, expected[i*broadcastFrameBytes:(i+1)*broadcastFrameBytes]) {
			t.Fatalf("packet %d PCMU payload mismatch", i)
		}
		for _, b := range pkt.Payload {
			if b != mulawSilence {
				t.Fatalf("packet %d silence byte = 0x%02x, want 0x%02x", i, b, mulawSilence)
			}
		}
	}
	waitForSIPRequest(t, h.sip, sip.BYE, nil)
}

func TestBroadcastNilManagerIsSafe(t *testing.T) {
	var nilManager *broadcastManager
	if list := nilManager.List(); list == nil || len(list) != 0 {
		t.Fatalf("nil manager List = %#v, want empty non-nil slice", list)
	}
	if nilManager.Stop(broadcastTestChannelID) {
		t.Fatal("nil manager Stop = true, want false")
	}
	if nilManager.handleInvite(nil, nil) {
		t.Fatal("nil manager handleInvite = true, want false")
	}
	if nilManager.handleBye("call") {
		t.Fatal("nil manager handleBye = true, want false")
	}
	nilManager.Close()
	if _, err := nilManager.Broadcast(context.Background(), core.VoiceBroadcastRequest{}); !errors.Is(err, ErrVoiceBroadcastDisabled) {
		t.Fatalf("nil manager Broadcast error = %v, want ErrVoiceBroadcastDisabled", err)
	}
}

func TestBroadcastModuleDisabled(t *testing.T) {
	module := &Module{}
	if _, err := module.Broadcast(context.Background(), core.VoiceBroadcastRequest{ChannelID: "c", Text: "hi"}); !errors.Is(err, ErrVoiceBroadcastDisabled) {
		t.Fatalf("disabled module Broadcast error = %v, want ErrVoiceBroadcastDisabled", err)
	}
	status := module.CascadeStatus()
	if status.Enabled || len(status.Sessions) != 0 || status.Sessions == nil {
		t.Fatalf("disabled cascade status = %+v", status)
	}
}
