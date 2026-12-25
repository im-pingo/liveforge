package webrtc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// These tests pin the HTTP resource semantics of WHIP (RFC 9725) and WHEP
// (draft-ietf-wish-whep-05) that sit outside the media negotiation itself.

func serveWebRTC(t *testing.T, m *Module, method, path, contentType, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rr := httptest.NewRecorder()
	m.httpSrv.Handler.ServeHTTP(rr, req)
	return rr
}

func createOfferWithDirection(t *testing.T, kind webrtc.RTPCodecType, direction webrtc.RTPTransceiverDirection) string {
	t.Helper()
	return createOfferWithKinds(t, direction, kind)
}

// createOfferWithKinds returns a pion offer with one transceiver per kind, all
// using direction.
func createOfferWithKinds(t *testing.T, direction webrtc.RTPTransceiverDirection, kinds ...webrtc.RTPCodecType) string {
	t.Helper()
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(me)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	for _, kind := range kinds {
		if _, err = pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: direction}); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	return offer.SDP
}

// createSendingOffer returns a pion offer with one sending track per entry of
// mimeTypes, plus a data channel when withDataChannel is set.
func createSendingOffer(t *testing.T, withDataChannel bool, mimeTypes ...string) string {
	t.Helper()
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(me)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	for i, mimeType := range mimeTypes {
		capability := webrtc.RTPCodecCapability{MimeType: mimeType, ClockRate: 90000}
		if strings.HasPrefix(mimeType, "audio/") {
			capability = webrtc.RTPCodecCapability{MimeType: mimeType, ClockRate: 48000, Channels: 2}
		}
		track, trackErr := webrtc.NewTrackLocalStaticSample(capability, fmt.Sprintf("track-%d", i), "offer")
		if trackErr != nil {
			t.Fatal(trackErr)
		}
		if _, err = pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
			t.Fatal(err)
		}
	}
	if withDataChannel {
		if _, err = pc.CreateDataChannel("probe", nil); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	return offer.SDP
}

// editOffer parses an SDP offer, applies edit, and marshals it again.
func editOffer(t *testing.T, offer string, edit func(*sdp.SessionDescription)) string {
	t.Helper()
	var parsed sdp.SessionDescription
	if err := parsed.UnmarshalString(offer); err != nil {
		t.Fatal(err)
	}
	edit(&parsed)
	out, err := parsed.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// markBundleOnly gives the sections at indexes port 0 and a=bundle-only, the
// form max-bundle offers use for every section after the first.
func markBundleOnly(parsed *sdp.SessionDescription, indexes ...int) {
	for _, index := range indexes {
		md := parsed.MediaDescriptions[index]
		md.MediaName.Port.Value = 0
		md.Attributes = append(md.Attributes, sdp.Attribute{Key: "bundle-only"})
	}
}

// moveSectionFirst makes the section at index the first one, and therefore the
// BUNDLE tag, keeping the BUNDLE group in section order.
func moveSectionFirst(parsed *sdp.SessionDescription, index int) {
	sections := parsed.MediaDescriptions
	reordered := append([]*sdp.MediaDescription{sections[index]}, append(append([]*sdp.MediaDescription{}, sections[:index]...), sections[index+1:]...)...)
	parsed.MediaDescriptions = reordered
	var mids []string
	for _, md := range reordered {
		if mid, ok := md.Attribute("mid"); ok {
			mids = append(mids, mid)
		}
	}
	for i, attr := range parsed.Attributes {
		if attr.Key == "group" && strings.HasPrefix(attr.Value, "BUNDLE") {
			parsed.Attributes[i].Value = "BUNDLE " + strings.Join(mids, " ")
		}
	}
}

// mediaDirections returns every direction attribute of the audio and video
// sections of an SDP. Data-channel sections are skipped: pion writes
// a=sendrecv there, and direction has no meaning for SCTP.
func mediaDirections(answer string) []string {
	var parsed sdp.SessionDescription
	if err := parsed.UnmarshalString(answer); err != nil {
		return nil
	}
	var directions []string
	for _, md := range parsed.MediaDescriptions {
		if md.MediaName.Media != "audio" && md.MediaName.Media != "video" {
			continue
		}
		for _, attr := range md.Attributes {
			if isMediaDirection(attr.Key) {
				directions = append(directions, attr.Key)
			}
		}
	}
	return directions
}

func requireOnlyDirection(t *testing.T, answer, want string) {
	t.Helper()
	directions := mediaDirections(answer)
	if len(directions) == 0 {
		t.Fatalf("answer has no media direction:\n%s", answer)
	}
	for _, direction := range directions {
		if direction != want {
			t.Fatalf("answer directions = %v, want %s only", directions, want)
		}
	}
}

func sessionFromLocation(t *testing.T, m *Module, rr *httptest.ResponseRecorder) *Session {
	t.Helper()
	resource := strings.TrimPrefix(rr.Header().Get("Location"), "/webrtc/session/")
	sess, ok := m.findSession(resource)
	if !ok {
		t.Fatalf("session %q from Location was not stored", resource)
	}
	t.Cleanup(sess.Close)
	return sess
}

// findSessionByID returns the live session whose ID, the WHIP publisher or
// WHEP subscriber ID, is id. Production lookups use the URL resource instead.
func findSessionByID(m *Module, id string) (*Session, bool) {
	var found *Session
	m.sessions.Range(func(_, value any) bool {
		if sess := value.(*Session); sess.id == id {
			found = sess
			return false
		}
		return true
	})
	return found, found != nil
}

func startWHIPSession(t *testing.T, m *Module, streamKey string) (*httptest.ResponseRecorder, *Session) {
	t.Helper()
	rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whip/"+streamKey, "application/sdp", createMinimalPublishOffer(t), nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("WHIP POST status = %d: %s", rr.Code, rr.Body.String())
	}
	return rr, sessionFromLocation(t, m, rr)
}

// publishTestStream gives a stream a live H.264 publisher with a sequence
// header, plus Opus audio when withAudio is set.
func publishTestStream(t *testing.T, s *core.Server, key string, withAudio bool) *core.Stream {
	t.Helper()
	stream, err := s.StreamHub().GetOrCreate(key)
	if err != nil {
		t.Fatal(err)
	}
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264}
	if withAudio {
		info.AudioCodec = avframe.CodecOpus
	}
	if err := stream.SetPublisher(&authorizationTestPublisher{id: key + "-publisher", info: info}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeSequenceHeader, 0, 0, []byte{0x01, 0x42, 0x00, 0x1e, 0xff}))
	return stream
}

func TestWHIPAndWHEPResourcesAnswerGETWithoutContent(t *testing.T) {
	m, _ := newTestModule(t)
	_, sess := startWHIPSession(t, m, "live/get-semantics")

	for path, want := range map[string]int{
		"/webrtc/whip/live/any":            http.StatusNoContent,
		"/webrtc/whep/live/any":            http.StatusOK,
		"/webrtc/session/" + sess.resource: http.StatusNoContent,
	} {
		// HEAD must return what GET returns, minus the body (RFC 9110 §9.3.2).
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rr := serveWebRTC(t, m, method, path, "", "", nil)
			if rr.Code != want || rr.Body.Len() != 0 {
				t.Errorf("%s %s = %d with %d body bytes, want %d without content", method, path, rr.Code, rr.Body.Len(), want)
			}
			link := rr.Header().Get("Link")
			if wantLink := strings.HasPrefix(path, "/webrtc/whep/"); wantLink != (link == whepProfileLink) {
				t.Errorf("%s %s Link = %q; only WHEP endpoints carry the profile relation", method, path, link)
			}
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if rr := serveWebRTC(t, m, method, "/webrtc/session/unknown", "", "", nil); rr.Code != http.StatusNotFound {
			t.Errorf("%s unknown session = %d, want 404", method, rr.Code)
		}
	}
}

func TestWHEPHeadAdvertisesDiscoveryProfile(t *testing.T) {
	m, _ := newTestModule(t)
	rr := serveWebRTC(t, m, http.MethodHead, "/webrtc/whep/live/any", "", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("HEAD WHEP endpoint = %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/sdp" {
		t.Errorf("HEAD Content-Type = %q, want application/sdp", got)
	}
	if got := rr.Header().Get("Link"); got != `<urn:ietf:params:whep>; rel="profile"` {
		t.Errorf("HEAD Link = %q, want the WHEP profile relation", got)
	}
	if rr.Body.Len() != 0 {
		t.Errorf("HEAD wrote %d body bytes", rr.Body.Len())
	}
	// draft-ietf-wish-whep-05 §4.2: the HEAD response carries the headers a
	// GET would return, including Content-Type and Link.
	get := serveWebRTC(t, m, http.MethodGet, "/webrtc/whep/live/any", "", "", nil)
	if get.Code != rr.Code {
		t.Errorf("GET WHEP endpoint = %d, HEAD = %d; they must agree", get.Code, rr.Code)
	}
	for _, header := range []string{"Content-Type", "Link"} {
		if got, want := get.Header().Get(header), rr.Header().Get(header); got != want {
			t.Errorf("GET %s = %q, HEAD %s = %q; they must agree", header, got, header, want)
		}
	}
	if got := serveWebRTC(t, m, http.MethodHead, "/webrtc/whip/live/any", "", "", nil).Header().Get("Link"); got != "" {
		t.Errorf("WHIP endpoint advertised Link %q; the profile relation is WHEP-only", got)
	}
}

func TestOptionsAdvertisesAcceptedMediaTypes(t *testing.T) {
	m, _ := newTestModule(t)
	for _, path := range []string{"/webrtc/whip/live/any", "/webrtc/whep/live/any"} {
		rr := serveWebRTC(t, m, http.MethodOptions, path, "", "", map[string]string{"Access-Control-Request-Method": "POST"})
		if rr.Code != http.StatusOK {
			t.Fatalf("OPTIONS %s = %d, want 200", path, rr.Code)
		}
		if got := rr.Header().Get("Accept-Post"); got != "application/sdp" {
			t.Errorf("OPTIONS %s Accept-Post = %q", path, got)
		}
	}
	rr := serveWebRTC(t, m, http.MethodOptions, "/webrtc/session/any", "", "", map[string]string{"Access-Control-Request-Method": "PATCH"})
	if rr.Code != http.StatusOK {
		t.Fatalf("OPTIONS session = %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Accept-Patch"); got != "application/trickle-ice-sdpfrag" {
		t.Errorf("OPTIONS session Accept-Patch = %q", got)
	}
	allowHeaders := rr.Header().Get("Access-Control-Allow-Headers")
	if !strings.Contains(allowHeaders, "If-Match") {
		t.Errorf("CORS Allow-Headers %q omit If-Match", allowHeaders)
	}
	if expose := rr.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(expose, "ETag") || !strings.Contains(expose, "Retry-After") {
		t.Errorf("CORS Expose-Headers %q omit ETag or Retry-After", expose)
	}
	if got := rr.Header().Get("Access-Control-Max-Age"); got != corsPreflightMaxAge {
		t.Errorf("CORS Max-Age = %q, want %s so browsers cache preflights", got, corsPreflightMaxAge)
	}
	if got := serveWebRTC(t, m, http.MethodOptions, "/webrtc/session/any/status", "", "", nil).Header().Get("Accept-Patch"); got != "" {
		t.Errorf("OPTIONS on the status sub-resource advertised Accept-Patch %q", got)
	}
}

func TestWHIPCreatedResponseCarriesStrongETagAndRecvonlyAnswer(t *testing.T) {
	m, _ := newTestModule(t)
	rr, sess := startWHIPSession(t, m, "live/etag")
	etag := rr.Header().Get("ETag")
	if len(etag) < 3 || etag[0] != '"' || etag[len(etag)-1] != '"' || strings.HasPrefix(etag, "W/") {
		t.Fatalf("ETag = %q, want a strong entity-tag", etag)
	}
	if etag != sess.etag {
		t.Fatalf("ETag = %q, session entity-tag = %q", etag, sess.etag)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/sdp" {
		t.Fatalf("201 Content-Type = %q, want application/sdp", got)
	}
	// createMinimalPublishOffer offers sendrecv; RFC 9725 requires recvonly.
	requireOnlyDirection(t, rr.Body.String(), "recvonly")
	_, other := startWHIPSession(t, m, "live/etag-other")
	if other.etag == sess.etag {
		t.Fatal("two sessions share one entity-tag")
	}
}

func TestSDPContentTypeIsMatchedAsAMediaType(t *testing.T) {
	m, _ := newTestModule(t)
	offer := createMinimalPublishOffer(t)
	accepted := serveWebRTC(t, m, http.MethodPost, "/webrtc/whip/live/mime-case", "Application/SDP; charset=utf-8", offer, nil)
	if accepted.Code != http.StatusCreated {
		t.Fatalf("Application/SDP with parameters = %d, want 201: %s", accepted.Code, accepted.Body.String())
	}
	sessionFromLocation(t, m, accepted)
	for _, contentType := range []string{"text/plain; x=application/sdp", "application/sdp-extra", ""} {
		for _, endpoint := range []string{"/webrtc/whip/live/mime-other", "/webrtc/whep/live/mime-other"} {
			if rr := serveWebRTC(t, m, http.MethodPost, endpoint, contentType, offer, nil); rr.Code != http.StatusUnsupportedMediaType {
				t.Errorf("POST %s with Content-Type %q = %d, want 415", endpoint, contentType, rr.Code)
			}
		}
	}
}

func TestWHEPAnswerIsSendonlyForSendrecvOffer(t *testing.T) {
	m, s := newTestModule(t)
	publishTestStream(t, s, "live/whep-direction", false)

	offer := createOfferWithDirection(t, webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverDirectionSendrecv)
	rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/whep-direction", "application/sdp", offer, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("WHEP POST = %d: %s", rr.Code, rr.Body.String())
	}
	sessionFromLocation(t, m, rr)
	requireOnlyDirection(t, rr.Body.String(), "sendonly")
	if etag := rr.Header().Get("ETag"); etag == "" {
		t.Error("WHEP 201 response has no ETag")
	}
}

func TestBundleOnlySectionsCountAsActiveMedia(t *testing.T) {
	m, s := newTestModule(t)

	t.Run("WHIP second sending video marked bundle-only is rejected", func(t *testing.T) {
		offer := editOffer(t, createSendingOffer(t, false, webrtc.MimeTypeH264, webrtc.MimeTypeH264), func(parsed *sdp.SessionDescription) {
			markBundleOnly(parsed, 1)
		})
		if rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whip/live/bundle-two-video", "application/sdp", offer, nil); rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("two sending video sections = %d, want 422: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("WHIP media behind a data-channel BUNDLE tag is accepted", func(t *testing.T) {
		offer := editOffer(t, createSendingOffer(t, true, webrtc.MimeTypeH264, webrtc.MimeTypeOpus), func(parsed *sdp.SessionDescription) {
			moveSectionFirst(parsed, 2)
			markBundleOnly(parsed, 1, 2)
		})
		rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whip/live/bundle-tagged-data", "application/sdp", offer, nil)
		if rr.Code != http.StatusCreated {
			t.Fatalf("bundle-only audio and video behind a data channel = %d, want 201: %s", rr.Code, rr.Body.String())
		}
		sessionFromLocation(t, m, rr)
		requireOnlyDirection(t, rr.Body.String(), "recvonly")
	})

	t.Run("WHIP duplicate directions use the first one, like pion", func(t *testing.T) {
		offer := editOffer(t, createSendingOffer(t, false, webrtc.MimeTypeH264, webrtc.MimeTypeH264), func(parsed *sdp.SessionDescription) {
			second := parsed.MediaDescriptions[1]
			second.Attributes = append(second.Attributes, sdp.Attribute{Key: "recvonly"})
		})
		if rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whip/live/duplicate-direction", "application/sdp", offer, nil); rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("second video with sendonly then recvonly = %d, want 422: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("WHEP bundle-only sendrecv audio is answered sendonly", func(t *testing.T) {
		publishTestStream(t, s, "live/bundle-whep", true)
		offer := editOffer(t, createOfferWithKinds(t, webrtc.RTPTransceiverDirectionSendrecv, webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio), func(parsed *sdp.SessionDescription) {
			markBundleOnly(parsed, 1)
		})
		rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/bundle-whep", "application/sdp", offer, nil)
		if rr.Code != http.StatusCreated {
			t.Fatalf("WHEP POST = %d: %s", rr.Code, rr.Body.String())
		}
		sessionFromLocation(t, m, rr)
		requireOnlyDirection(t, rr.Body.String(), "sendonly")
		// pion answers an m=audio line even when no track is attached, so the
		// proof that the bundle-only section was served is a local track.
		if !sectionCarriesTrack(rr.Body.String(), "audio") {
			t.Fatalf("answer attaches no audio track for the bundle-only audio offer:\n%s", rr.Body.String())
		}
	})
}

// sectionCarriesTrack reports whether an SDP section of kind declares a local
// media source (a=msid or a=ssrc), which pion writes only for attached tracks.
func sectionCarriesTrack(answer, kind string) bool {
	var parsed sdp.SessionDescription
	if err := parsed.UnmarshalString(answer); err != nil {
		return false
	}
	for _, md := range parsed.MediaDescriptions {
		if md.MediaName.Media != kind {
			continue
		}
		for _, attr := range md.Attributes {
			if attr.Key == "msid" || attr.Key == "ssrc" {
				return true
			}
		}
	}
	return false
}

func requireWHEPNotLive(t *testing.T, rr *httptest.ResponseRecorder, wantBody string) {
	t.Helper()
	if rr.Code != http.StatusConflict {
		t.Fatalf("WHEP POST = %d, want 409: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Retry-After"); got != whepRetryAfterSeconds {
		t.Fatalf("Retry-After = %q, want %q", got, whepRetryAfterSeconds)
	}
	if !strings.Contains(rr.Body.String(), wantBody) {
		t.Fatalf("body = %q, want it to mention %q", rr.Body.String(), wantBody)
	}
}

// atAdmissionStage installs a WHEP admission hook that runs action once at
// stage, and removes it when the test ends.
func atAdmissionStage(t *testing.T, m *Module, stage whepAdmissionStage, action func()) {
	t.Helper()
	var once sync.Once
	m.whepAdmissionHook = func(reached whepAdmissionStage) {
		if reached == stage {
			once.Do(action)
		}
	}
	t.Cleanup(func() { m.whepAdmissionHook = nil })
}

func TestWHEPNotLiveReturnsConflictWithRetryAfter(t *testing.T) {
	m, s := newTestModule(t)
	offer := createMinimalOffer(t)

	t.Run("missing stream", func(t *testing.T) {
		requireWHEPNotLive(t, serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/not-live", "application/sdp", offer, nil), "not publishing")
	})

	t.Run("stream without a publisher", func(t *testing.T) {
		if _, err := s.StreamHub().GetOrCreate("live/idle"); err != nil {
			t.Fatal(err)
		}
		requireWHEPNotLive(t, serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/idle", "application/sdp", offer, nil), "not publishing")
	})

	t.Run("generation ends while startup is pending", func(t *testing.T) {
		stream, err := s.StreamHub().GetOrCreate("live/startup-pending")
		if err != nil {
			t.Fatal(err)
		}
		// H.264 without a sequence header keeps viewer startup pending.
		pub := &authorizationTestPublisher{id: "pending-publisher", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
		if err := stream.SetPublisher(pub); err != nil {
			t.Fatal(err)
		}
		// End the generation just after the handler starts waiting. Ending it
		// before the wait begins reaches the same answer, so the result does
		// not depend on scheduling.
		atAdmissionStage(t, m, whepStageBeforeStartupWait, func() {
			go func() {
				time.Sleep(20 * time.Millisecond)
				stream.RemovePublisherIf(pub)
			}()
		})
		// The startup wait has no deadline of its own, so the request carries a
		// context the test cancels if the generation end is never observed.
		// Without it a failure would leave the handler running and block the
		// module Close cleanup until the go test timeout.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webrtc/whep/live/startup-pending", strings.NewReader(offer))
		req.Header.Set("Content-Type", "application/sdp")
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			rr := httptest.NewRecorder()
			m.httpSrv.Handler.ServeHTTP(rr, req)
			done <- rr
		}()
		select {
		case rr := <-done:
			requireWHEPNotLive(t, rr, "startup unavailable")
		case <-time.After(5 * time.Second):
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
			t.Fatal("WHEP request did not finish after its generation ended")
		}
	})
}

func TestWHEPGenerationRacesAreAnsweredAsNotLive(t *testing.T) {
	m, s := newTestModule(t)

	t.Run("publisher generation ends before the subscriber is admitted", func(t *testing.T) {
		stream := publishTestStream(t, s, "live/race-admission", false)
		atAdmissionStage(t, m, whepStageBeforeSubscribe, stream.RemovePublisher)
		rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/race-admission", "application/sdp", createMinimalOffer(t), nil)
		requireWHEPNotLive(t, rr, "no longer active")
		if got := s.ConnectionCount(); got != 0 {
			t.Fatalf("connection count after the rejected race = %d, want 0", got)
		}
	})

	t.Run("simulcast generation ends before the layer is acquired", func(t *testing.T) {
		parent, err := s.StreamHub().GetOrCreate("live/race-simulcast")
		if err != nil {
			t.Fatal(err)
		}
		pub := &authorizationTestPublisher{id: "race-simulcast", info: &avframe.MediaInfo{VideoCodec: avframe.CodecVP8}}
		if err := parent.SetPublisher(pub); err != nil {
			t.Fatal(err)
		}
		if _, err := parent.AttachSimulcast(pub, simulcastTestConfig(false).Layers, false); err != nil {
			t.Fatal(err)
		}
		atAdmissionStage(t, m, whepStageBeforeAcquire, func() { parent.RemovePublisherIf(pub) })
		rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/race-simulcast", "application/sdp", createMinimalOffer(t), nil)
		requireWHEPNotLive(t, rr, "no longer active")
		if got := parent.TotalSubscribers(); got != 0 {
			t.Fatalf("subscribers after the rejected race = %d, want 0", got)
		}
	})

	t.Run("classification", func(t *testing.T) {
		for _, err := range []error{core.ErrSimulcastGenerationEnded, fmt.Errorf("acquire: %w", core.ErrSimulcastGenerationEnded)} {
			if !generationEnded(err) {
				t.Errorf("generationEnded(%v) = false, want true", err)
			}
		}
		if generationEnded(errors.New("max subscribers per stream limit reached (1)")) {
			t.Error("a capacity error was classified as an ended generation")
		}
	})
}

func TestWHIPRejectsUnsupportedTrackCountsWith422(t *testing.T) {
	m, _ := newTestModule(t)
	offer := createSendingOffer(t, false, webrtc.MimeTypeH264, webrtc.MimeTypeH264)
	rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whip/live/two-video", "application/sdp", offer, nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("two video tracks = %d, want 422: %s", rr.Code, rr.Body.String())
	}
	recvOnly := createOfferWithDirection(t, webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverDirectionRecvonly)
	if rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whip/live/no-tracks", "application/sdp", recvOnly, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("offer without a sending track = %d, want 422: %s", rr.Code, rr.Body.String())
	}

	// The simulcast branch must carry the same 422 marker.
	const rids = "a=rid:l send\r\na=rid:h send\r\na=rid:m send\r\na=simulcast:send l;h;m\r\n"
	for name, extra := range map[string]string{
		"second video": "m=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendonly\r\na=rtpmap:96 VP8/90000\r\n",
		"two audio":    "m=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=sendonly\r\na=rtpmap:111 opus/48000/2\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=sendonly\r\na=rtpmap:111 opus/48000/2\r\n",
	} {
		if _, err := parseWHIPSimulcastOffer(simulcastTestOffer(rids+extra), simulcastTestConfig(false)); !errors.Is(err, errUnsupportedWHIPTracks) {
			t.Errorf("simulcast with %s: error = %v, want errUnsupportedWHIPTracks", name, err)
		}
	}
}

func TestSessionURLIsNotThePublisherOrSubscriberID(t *testing.T) {
	m, s := newTestModule(t)
	_, whip := startWHIPSession(t, m, "live/capability")
	// The WHIP publisher reports the session ID as its ID once media arrives.
	publisherID := whip.id
	if whip.resource == "" || whip.resource == publisherID || len(whip.resource) != 32 {
		t.Fatalf("session ID %q, resource %q: the resource must be a separate 128-bit secret", publisherID, whip.resource)
	}
	for _, method := range []string{http.MethodDelete, http.MethodPatch, http.MethodGet} {
		rr := serveWebRTC(t, m, method, "/webrtc/session/"+publisherID, "application/trickle-ice-sdpfrag", "a=end-of-candidates\r\n", nil)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s with the publisher ID = %d, want 404", method, rr.Code)
		}
	}
	if whip.isClosed() {
		t.Fatal("a request naming the publisher ID closed the session")
	}

	publishTestStream(t, s, "live/capability-play", false)
	rr := serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/capability-play", "application/sdp", createMinimalOffer(t), nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("WHEP POST = %d: %s", rr.Code, rr.Body.String())
	}
	whep := sessionFromLocation(t, m, rr)
	if whep.resource == whep.id {
		t.Fatal("WHEP session URL reuses the subscriber ID")
	}
	if rr := serveWebRTC(t, m, http.MethodGet, "/webrtc/session/"+whep.id+"/status", "", "", nil); rr.Code != http.StatusNotFound {
		t.Errorf("status with the subscriber ID = %d, want 404", rr.Code)
	}
}

func remoteCandidateApplied(pc *webrtc.PeerConnection, ip string, port int32) bool {
	for _, stat := range pc.GetStats() {
		if candidate, ok := stat.(webrtc.ICECandidateStats); ok && candidate.Type == webrtc.StatsTypeRemoteCandidate && candidate.IP == ip && candidate.Port == port {
			return true
		}
	}
	return false
}

func TestSessionPatchFollowsTrickleICESemantics(t *testing.T) {
	m, _ := newTestModule(t)
	_, sess := startWHIPSession(t, m, "live/patch")
	path := "/webrtc/session/" + sess.resource
	ufrag, pwd := iceCredentials(sess.pc.RemoteDescription().SDP)
	if ufrag == "" || pwd == "" {
		t.Fatal("remote description has no ICE credentials")
	}
	fragment := func(candidates ...string) string {
		body := "a=ice-ufrag:" + ufrag + "\r\na=ice-pwd:" + pwd + "\r\nm=audio 9 RTP/AVP 0\r\na=mid:0\r\n"
		for _, candidate := range candidates {
			body += "a=" + candidate + "\r\n"
		}
		return body + "a=end-of-candidates\r\n"
	}
	trickle := fragment(
		"candidate:1 1 udp 2130706431 192.0.2.10 50000 typ host",
		"candidate:2 1 sctp 1 192.0.2.11 50001 typ host",
	)

	tests := []struct {
		name        string
		contentType string
		body        string
		headers     map[string]string
		want        int
	}{
		{name: "sdp answer outside a counter-offer", contentType: "application/sdp", body: "v=0\r\n", want: http.StatusUnprocessableEntity},
		{name: "unknown media type", contentType: "text/plain", body: "candidate", want: http.StatusUnsupportedMediaType},
		{name: "missing media type", body: trickle, want: http.StatusUnsupportedMediaType},
		{name: "malformed fragment", contentType: "application/trickle-ice-sdpfrag", body: "not a fragment", want: http.StatusBadRequest},
		{name: "malformed candidate", contentType: "application/trickle-ice-sdpfrag", body: fragment("candidate:garbage"), want: http.StatusBadRequest},
		{name: "oversized fragment", contentType: "application/trickle-ice-sdpfrag", body: "a=x:" + strings.Repeat("y", maxTrickleFragmentBytes) + "\r\n", want: http.StatusRequestEntityTooLarge},
		{name: "stale entity-tag", contentType: "application/trickle-ice-sdpfrag", body: trickle, headers: map[string]string{"If-Match": `"stale"`}, want: http.StatusPreconditionFailed},
		{name: "weak entity-tag never matches strongly", contentType: "application/trickle-ice-sdpfrag", body: trickle, headers: map[string]string{"If-Match": "W/" + sess.etag}, want: http.StatusPreconditionFailed},
		{name: "ice restart", contentType: "application/trickle-ice-sdpfrag", body: "a=ice-ufrag:newufrag\r\na=ice-pwd:newpasswordnewpasswordxx\r\n", headers: map[string]string{"If-Match": "*"}, want: http.StatusUnprocessableEntity},
		{name: "trickle with current entity-tag", contentType: "application/trickle-ice-sdpfrag", body: trickle, headers: map[string]string{"If-Match": sess.etag}, want: http.StatusNoContent},
		{name: "trickle with an entity-tag list", contentType: "application/trickle-ice-sdpfrag", body: trickle, headers: map[string]string{"If-Match": `"other", ` + sess.etag}, want: http.StatusNoContent},
		{name: "trickle without entity-tag", contentType: "application/trickle-ice-sdpfrag; charset=utf-8", body: trickle, want: http.StatusNoContent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rr := serveWebRTC(t, m, http.MethodPatch, path, tt.contentType, tt.body, tt.headers)
			if rr.Code != tt.want {
				t.Fatalf("PATCH = %d, want %d: %s", rr.Code, tt.want, rr.Body.String())
			}
			if rr.Code == http.StatusNoContent && (rr.Body.Len() != 0 || rr.Header().Get("ETag") != "") {
				t.Fatalf("trickle response carried a body (%d bytes) or ETag %q", rr.Body.Len(), rr.Header().Get("ETag"))
			}
		})
	}

	t.Run("repeated If-Match field lines are combined", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(trickle))
		req.Header.Set("Content-Type", "application/trickle-ice-sdpfrag")
		req.Header.Add("If-Match", `"stale"`)
		req.Header.Add("If-Match", sess.etag)
		rr := httptest.NewRecorder()
		m.httpSrv.Handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("PATCH with a stale and the current tag on separate lines = %d, want 204", rr.Code)
		}
	})

	deadline := time.Now().Add(3 * time.Second)
	for !remoteCandidateApplied(sess.pc, "192.0.2.10", 50000) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !remoteCandidateApplied(sess.pc, "192.0.2.10", 50000) {
		t.Fatal("the trickled UDP candidate never reached the ICE agent")
	}
	if remoteCandidateApplied(sess.pc, "192.0.2.11", 50001) {
		t.Fatal("the unsupported sctp candidate was applied instead of discarded")
	}
	if _, ok := m.findSession(sess.resource); !ok {
		t.Fatal("a rejected ICE restart terminated the session")
	}
}

func TestTrickleBudgetStopsApplyingCandidates(t *testing.T) {
	m, _ := newTestModule(t)
	_, sess := startWHIPSession(t, m, "live/trickle-budget")
	path := "/webrtc/session/" + sess.resource
	var budget strings.Builder
	for i := 0; i < 256; i++ {
		fmt.Fprintf(&budget, "a=candidate:%d 1 udp 2130706431 192.0.2.20 %d typ host\r\n", i+1, 40000+i)
	}
	if rr := serveWebRTC(t, m, http.MethodPatch, path, "application/trickle-ice-sdpfrag", budget.String(), nil); rr.Code != http.StatusNoContent {
		t.Fatalf("PATCH with 256 candidates = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	beyond := "a=candidate:999 1 udp 2130706431 192.0.2.21 41000 typ host\r\n"
	if rr := serveWebRTC(t, m, http.MethodPatch, path, "application/trickle-ice-sdpfrag", beyond, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("PATCH beyond the session budget = %d, want 204 (discarded silently): %s", rr.Code, rr.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for !remoteCandidateApplied(sess.pc, "192.0.2.20", 40255) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !remoteCandidateApplied(sess.pc, "192.0.2.20", 40255) {
		t.Fatal("the last candidate inside the budget never reached the ICE agent")
	}
	// A candidate handed to pion after the budgeted ones would appear within
	// this window; the correct code never hands it over.
	time.Sleep(500 * time.Millisecond)
	if remoteCandidateApplied(sess.pc, "192.0.2.21", 41000) {
		t.Fatal("a candidate beyond the session budget was applied")
	}
}

func TestTrickleCandidateBudgetIsPerSession(t *testing.T) {
	first, second := &Session{}, &Session{}
	if got := first.claimTrickleCandidates(200); got != 200 {
		t.Fatalf("first claim = %d, want 200", got)
	}
	if got := first.claimTrickleCandidates(100); got != maxSessionTrickleCandidates-200 {
		t.Fatalf("second claim = %d, want %d", got, maxSessionTrickleCandidates-200)
	}
	if got := first.claimTrickleCandidates(1); got != 0 {
		t.Fatalf("claim after the budget is spent = %d, want 0", got)
	}
	// A spent session leaves other sessions with their full budget.
	if got := second.claimTrickleCandidates(maxSessionTrickleCandidates + 10); got != maxSessionTrickleCandidates {
		t.Fatalf("claim on another session = %d, want %d", got, maxSessionTrickleCandidates)
	}
	if got := first.claimTrickleCandidates(1); got != 0 {
		t.Fatalf("first session after another one claimed = %d, want 0", got)
	}
}

func TestTrickleFragmentParserBoundsInput(t *testing.T) {
	const valid = "a=candidate:1 1 udp 1 192.0.2.1 1 typ host\r\n"
	if _, err := parseTrickleFragment([]byte("a=candidate:1 1 udp 1 192.0.2.1 1 typ host\na=end-of-candidates\n")); err != nil {
		t.Fatalf("LF-separated fragment rejected: %v", err)
	}
	// The documented bound is 256 candidates per PATCH.
	if frag, err := parseTrickleFragment([]byte(strings.Repeat(valid, 256))); err != nil || len(frag.candidates) != 256 {
		t.Fatalf("fragment at the candidate bound: %d candidates, err %v", len(frag.candidates), err)
	}
	var many bytes.Buffer
	for i := 0; i < 257; i++ {
		many.WriteString(valid)
	}
	if _, err := parseTrickleFragment(many.Bytes()); err == nil {
		t.Fatal("fragment above the candidate bound accepted")
	}
	if _, err := parseTrickleFragment([]byte("a=ice-ufrag:one\r\na=ice-ufrag:two\r\n")); err == nil {
		t.Fatal("conflicting ufrags accepted")
	}
	if _, err := parseTrickleFragment([]byte("")); err == nil {
		t.Fatal("empty fragment accepted")
	}
}

func TestCandidateSyntaxFollowsRFC8839(t *testing.T) {
	for _, value := range []string{
		"1 1 udp 2130706431 192.0.2.1 50000 typ host",
		"842163049 1 UDP 1677729535 198.51.100.7 46154 TYP srflx raddr 0.0.0.0 rport 0 generation 0 ufrag EEtu network-cost 999",
		"a+b/c 2 tcp 1518280447 2001:db8::1 9 typ host tcptype active",
		"4 1 udp 2113937151 9b36eaac-bb2e-49bb-bb78-21c41c499900.local 51234 typ host",
		"5 1 sctp 1 192.0.2.11 50001 typ host",
		"6 256 udp 0 192.0.2.1 0 typ relay",
	} {
		if !validCandidateSyntax(value) {
			t.Errorf("rejected well-formed candidate %q", value)
		}
	}
	for _, value := range []string{
		"garbage",
		"1 1 udp 1 192.0.2.1 50000 host",
		"1 1 udp 1 192.0.2.1 50000 type host",
		"1 x udp 1 192.0.2.1 50000 typ host",
		"1 0 udp 1 192.0.2.1 50000 typ host",
		"1 257 udp 1 192.0.2.1 50000 typ host",
		"1 1 udp 4294967296 192.0.2.1 50000 typ host",
		"1 1 udp -1 192.0.2.1 50000 typ host",
		"1 1 udp 1 192.0.2.1 65536 typ host",
		"1 1 udp 1 192.0.2.1 port typ host",
		strings.Repeat("f", 33) + " 1 udp 1 192.0.2.1 50000 typ host",
		"bad*foundation 1 udp 1 192.0.2.1 50000 typ host",
	} {
		if validCandidateSyntax(value) {
			t.Errorf("accepted malformed candidate %q", value)
		}
	}
}

func firstDirection(attrs []sdp.Attribute) string {
	for _, attr := range attrs {
		if isMediaDirection(attr.Key) {
			return attr.Key
		}
	}
	return ""
}

func TestReceiveOnlyWHEPOfferRewritesOnlySendrecvMedia(t *testing.T) {
	const header = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	video := func(port string, attrs ...string) string {
		s := "m=video " + port + " UDP/TLS/RTP/SAVPF 96\r\nc=IN IP4 0.0.0.0\r\na=mid:v\r\na=rtpmap:96 H264/90000\r\n"
		for _, attr := range attrs {
			s += "a=" + attr + "\r\n"
		}
		return s
	}
	const data = "m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\nc=IN IP4 0.0.0.0\r\na=mid:d\r\n"
	tests := []struct {
		name string
		sdp  string
		want []string // directions of the audio/video sections after rewriting
	}{
		{"explicit sendrecv", header + video("9", "sendrecv"), []string{"recvonly"}},
		{"implicit default", header + video("9"), []string{"recvonly"}},
		{"session-level sendrecv", header + "a=sendrecv\r\n" + video("9"), []string{"recvonly"}},
		{"session-level recvonly", header + "a=recvonly\r\n" + video("9"), []string{""}},
		{"media recvonly", header + video("9", "recvonly"), []string{"recvonly"}},
		{"media sendonly", header + video("9", "sendonly"), []string{"sendonly"}},
		{"rejected section", header + video("0", "sendrecv"), []string{"sendrecv"}},
		{"bundle-only section", header + video("0", "sendrecv", "bundle-only"), []string{"recvonly"}},
		{"duplicate directions use the first", header + video("9", "sendrecv", "recvonly"), []string{"recvonly"}},
		{"data channel untouched", header + video("9", "recvonly") + data, []string{"recvonly"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := receiveOnlyWHEPOffer(tt.sdp)
			var parsed sdp.SessionDescription
			if err := parsed.UnmarshalString(out); err != nil {
				t.Fatalf("rewritten offer does not parse: %v\n%s", err, out)
			}
			var got []string
			for _, md := range parsed.MediaDescriptions {
				if md.MediaName.Media == "application" {
					if dir := firstDirection(md.Attributes); dir != "" {
						t.Fatalf("data channel section gained direction %q", dir)
					}
					continue
				}
				got = append(got, firstDirection(md.Attributes))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("directions = %v, want %v", got, tt.want)
			}
		})
	}
	if bad := "not sdp"; receiveOnlyWHEPOffer(bad) != bad {
		t.Fatal("unparseable offer must be returned unchanged")
	}
	rewritten := receiveOnlyWHEPOffer(header + video("9", "sendrecv", "recvonly"))
	if strings.Count(rewritten, "a=recvonly") != 1 || strings.Contains(rewritten, "a=sendrecv") {
		t.Fatalf("rewritten section must carry exactly one direction:\n%s", rewritten)
	}
}

func TestPeerConnectionTerminalStatesCloseSessions(t *testing.T) {
	for state, want := range map[webrtc.PeerConnectionState]bool{
		webrtc.PeerConnectionStateNew:          false,
		webrtc.PeerConnectionStateConnecting:   false,
		webrtc.PeerConnectionStateConnected:    false,
		webrtc.PeerConnectionStateDisconnected: false,
		webrtc.PeerConnectionStateFailed:       true,
		webrtc.PeerConnectionStateClosed:       true,
	} {
		if got := closesSession(state); got != want {
			t.Errorf("closesSession(%s) = %v, want %v", state, got, want)
		}
	}
}

func TestAnswersAdvertiseRTCPMuxWithoutRTCPMuxOnly(t *testing.T) {
	m, s := newTestModule(t)
	whipRR, _ := startWHIPSession(t, m, "live/rtcp-mux")

	publishTestStream(t, s, "live/rtcp-mux-whep", false)
	whepRR := serveWebRTC(t, m, http.MethodPost, "/webrtc/whep/live/rtcp-mux-whep", "application/sdp", createMinimalOffer(t), nil)
	if whepRR.Code != http.StatusCreated {
		t.Fatalf("WHEP POST = %d: %s", whepRR.Code, whepRR.Body.String())
	}
	sessionFromLocation(t, m, whepRR)
	for name, answer := range map[string]string{"WHIP": whipRR.Body.String(), "WHEP": whepRR.Body.String()} {
		// RFC 9725 §4.4.1 asks endpoints for a=rtcp-mux-only, but RFC 8858 §3
		// and §4.3 forbid it in an SDP answer; answers follow RFC 8858.
		if strings.Contains(answer, "rtcp-mux-only") {
			t.Errorf("%s answer contains a=rtcp-mux-only, which RFC 8858 forbids in an answer", name)
		}
		if !strings.Contains(answer, "a=rtcp-mux") {
			t.Errorf("%s answer has no a=rtcp-mux line", name)
		}
	}
}
