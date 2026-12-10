package sipgateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/google/uuid"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/audiocodec"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/sdp"
)

// ErrStreamInUse indicates an interactive outbound call targeted a stream
// that already has a publisher.
var ErrStreamInUse = errors.New("SIP gateway stream already has a publisher")

// interactiveCodecPreference orders the audio codecs offered by outbound
// voice AI calls. Opus and G.722 need the FFmpeg-backed audiocodec build; a
// portable build offers G.711 only so the voice bridge can always transcode.
var interactiveCodecPreference = []string{"OPUS", "G722", "PCMA", "PCMU"}

// interactiveCodecs returns the configured codecs offered by interactive
// calls, in preference order.
func (gw *Gateway) interactiveCodecs() []negotiatedCodec {
	codecs := make([]negotiatedCodec, 0, len(interactiveCodecPreference))
	for _, name := range interactiveCodecPreference {
		if codec, ok := configuredCodecForEncoding(gw.codecs, name); ok {
			if (codec.Codec == avframe.CodecG722 || codec.Codec == avframe.CodecOpus) && !audiocodec.FFmpegEnabled() {
				continue
			}
			codecs = append(codecs, codec)
		}
	}
	return codecs
}

// DialInteractive establishes an outbound call whose remote media is
// published into streamKey and whose playback audio is supplied through
// PlayAudio. This is the duplex counterpart of Dial: Dial plays a publishing
// stream to the remote side, while an interactive call publishes the remote
// side into a stream and accepts queued playback.
func (gw *Gateway) DialInteractive(ctx context.Context, targetURI, streamKey string) (string, error) {
	if targetURI == "" {
		return "", ErrTargetRequired
	}
	if strings.TrimSpace(streamKey) == "" {
		return "", errors.New("SIP gateway stream key is required")
	}
	reqURI, err := parseTargetURI(targetURI, gw.sipService.Domain())
	if err != nil {
		return "", err
	}
	codecs := gw.interactiveCodecs()
	if len(codecs) == 0 {
		gw.metrics.setupFailures.Add(1)
		gw.metrics.codecFailures.Add(1)
		return "", ErrCodecMismatch
	}
	stream, err := gw.hub.GetOrCreate(streamKey)
	if err != nil {
		gw.metrics.setupFailures.Add(1)
		return "", err
	}
	if stream.Publisher() != nil {
		gw.metrics.setupFailures.Add(1)
		return "", ErrStreamInUse
	}

	callID := uuid.NewString()
	if reserveErr := gw.reserveCall(callID); reserveErr != nil {
		gw.metrics.setupFailures.Add(1)
		if errors.Is(reserveErr, ErrCallCapacity) {
			gw.metrics.capacityRejections.Add(1)
		}
		return "", reserveErr
	}
	defer gw.cancelReservation(callID)

	audioPair, err := gw.portAlloc.AllocateBoundUDPPair("udp", nil)
	if err != nil {
		gw.metrics.setupFailures.Add(1)
		gw.metrics.portExhaustions.Add(1)
		return "", fmt.Errorf("%w: %w", ErrPortExhausted, err)
	}
	rtpPort, rtcpPort := audioPair.RTPPort, audioPair.RTCPPort
	portsOwned := true
	defer func() {
		if portsOwned {
			gw.releaseBoundUDPPair(audioPair)
		}
	}()

	offerBody := buildOfferSDP(gw.localIP, rtpPort, codecs)
	fromURI := sip.Uri{User: gw.sipService.ServerID(), Host: gw.sipService.Domain()}

	inviteReq := sip.NewRequest(sip.INVITE, reqURI)
	inviteReq.SetBody(offerBody)
	inviteReq.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	inviteReq.AppendHeader(&sip.FromHeader{Address: fromURI, Params: sip.NewParams()})
	inviteReq.AppendHeader(&sip.ToHeader{Address: reqURI})
	callIDHeader := sip.CallIDHeader(callID)
	inviteReq.AppendHeader(&callIDHeader)

	invTx, err := gw.sendInvite(ctx, inviteReq)
	if err != nil {
		gw.metrics.setupFailures.Add(1)
		return "", fmt.Errorf("send INVITE: %w", err)
	}
	dialog := newDialogTeardown(invTx)
	teardownOnReturn := true
	defer func() {
		if teardownOnReturn {
			_ = dialog.abort()
		}
	}()

	select {
	case <-ctx.Done():
		gw.metrics.setupFailures.Add(1)
		return "", ctx.Err()
	case <-invTx.Done():
	}
	resp := invTx.Response()
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		gw.metrics.setupFailures.Add(1)
		if resp != nil {
			return "", fmt.Errorf("INVITE rejected: %d %s", resp.StatusCode, resp.Reason)
		}
		return "", fmt.Errorf("INVITE failed: no response")
	}

	ackCtx, cancelACK := context.WithTimeout(context.Background(), 5*time.Second)
	err = invTx.SendACK(ackCtx)
	cancelACK()
	if err != nil {
		gw.metrics.setupFailures.Add(1)
		return "", fmt.Errorf("send ACK: %w", err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		gw.metrics.setupFailures.Add(1)
		return "", ctxErr
	}

	answerSDP, err := sdp.Parse(resp.Body())
	if err != nil {
		gw.metrics.setupFailures.Add(1)
		return "", fmt.Errorf("parse answer SDP: %w", err)
	}
	var audioMedia *sdp.MediaDescription
	for _, m := range answerSDP.Media {
		if m.Type == "audio" {
			audioMedia = m
		}
	}
	if audioMedia == nil {
		gw.metrics.setupFailures.Add(1)
		return "", fmt.Errorf("no audio in answer SDP")
	}
	preferred := make([]string, len(codecs))
	for i, offered := range codecs {
		preferred[i] = offered.EncodingName
	}
	nc, ok := negotiateCodec(audioMedia, preferred)
	if !ok {
		gw.metrics.setupFailures.Add(1)
		gw.metrics.codecFailures.Add(1)
		return "", ErrCodecMismatch
	}

	cs := newCallSession(callID, streamKey, nc, "outbound", rtpPort, rtcpPort)
	cs.setDialogRoute(inviteReq, resp)
	cs.configureMediaSockets(audioPair.RTPConn, audioPair.RTCPConn)
	cs.dialog = dialog
	gw.configureSession(cs)
	if err := gw.activateReservedCall(cs); err != nil {
		gw.metrics.setupFailures.Add(1)
		return "", err
	}
	portsOwned = false

	remoteIP := remoteAddress(answerSDP)
	// startInbound installs the call publisher on the stream and starts both
	// the receive path (remote audio into the stream) and the playback path
	// (PlayAudio out to the remote).
	if err := cs.startInbound(stream, remoteIP, audioMedia.Port); err != nil {
		gw.metrics.setupFailures.Add(1)
		gw.finishSession(cs, CallStateEnded, err)
		return "", fmt.Errorf("start interactive outbound: %w", err)
	}

	cs.mu.RLock()
	startup := cs.startupSnapshot
	cs.mu.RUnlock()
	publishCtx := &core.EventContext{
		StreamKey:           streamKey,
		StreamInstanceID:    startup.StreamInstanceID,
		PublisherGeneration: startup.Generation,
		PublisherID:         "sip-" + callID,
		Protocol:            "sip",
		RemoteAddr:          fmt.Sprintf("%s:%d", remoteIP, audioMedia.Port),
		Extra:               map[string]any{"direction": "outbound", "call_id": callID},
	}
	var lifecycleErr error
	if !cs.startPublishLifecycle(func() error {
		lifecycleErr = gw.eventBus.EmitAsync(core.EventPublish, publishCtx)
		return lifecycleErr
	}) {
		gw.metrics.setupFailures.Add(1)
		if lifecycleErr == nil {
			lifecycleErr = errors.New("outbound session terminated during publish setup")
		}
		gw.finishSession(cs, CallStateEnded, lifecycleErr)
		return "", lifecycleErr
	}
	teardownOnReturn = false
	gw.metrics.callsStarted.Add(1)

	slog.Info("interactive outbound call established", "module", "sipgateway",
		"call", callID, "stream", streamKey, "codec", nc.EncodingName)
	return callID, nil
}
