package webrtc

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// HTTP resource semantics of WHIP (RFC 9725) and WHEP
// (draft-ietf-wish-whep-05) outside the offer/answer itself: GET and HEAD
// discovery, OPTIONS advertisement, entity-tags, and trickle ICE PATCH.

const (
	sdpContentType        = "application/sdp"
	trickleICEContentType = "application/trickle-ice-sdpfrag"

	// whepProfileLink identifies a WHEP endpoint in HEAD responses
	// (draft-ietf-wish-whep-05 §4.2).
	whepProfileLink = `<urn:ietf:params:whep>; rel="profile"`

	// whepRetryAfterSeconds is the Retry-After hint returned with 409 when a
	// stream has no live publisher (draft-ietf-wish-whep-05 §4.3.9).
	whepRetryAfterSeconds = "2"

	maxTrickleFragmentBytes = 64 << 10
	maxTrickleCandidates    = 256

	// maxSessionTrickleCandidates bounds the remote candidates one session
	// applies over all PATCH requests; later candidates are discarded silently.
	maxSessionTrickleCandidates = 256

	// iceGatheringWait caps how long an answer waits for host and server
	// reflexive candidates; slow STUN or TURN servers must not stall signaling.
	iceGatheringWait = 500 * time.Millisecond
)

// errUnsupportedWHIPTracks marks offers whose number of sending audio or video
// tracks the ingest cannot represent; RFC 9725 §4.4.2 requires 422.
var errUnsupportedWHIPTracks = errors.New("unsupported number of media tracks")

// newICEETag returns a strong entity-tag for one ICE session. Sessions never
// restart ICE, so the tag is fixed for the session's lifetime.
func newICEETag() string {
	return `"` + randomHex() + `"`
}

// newSessionResource returns the unguessable path segment of a session URL.
// It is deliberately distinct from the session ID, which management views and
// lifecycle events expose as the publisher or subscriber ID: knowing that ID
// must not allow deleting or patching the session.
func newSessionResource() string {
	return randomHex()
}

// randomHex returns 16 random bytes as lowercase hex.
func randomHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand.Read never returns an error since Go 1.24; it aborts the
		// process instead of returning predictable bytes.
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return hex.EncodeToString(b[:])
}

// isSDPContentType reports whether a Content-Type header names
// application/sdp; media types are case-insensitive and parameters are
// ignored.
func isSDPContentType(header string) bool {
	mediaType, _, err := mime.ParseMediaType(header)
	return err == nil && mediaType == sdpContentType
}

// waitForICEGathering waits for candidate gathering to finish, at most
// iceGatheringWait. Create the promise before SetLocalDescription starts
// gathering so a fast completion is never missed.
func waitForICEGathering(complete <-chan struct{}) {
	timer := time.NewTimer(iceGatheringWait)
	defer timer.Stop()
	select {
	case <-complete:
	case <-timer.C:
	}
}

// handleWHIPEndpointGet answers GET and HEAD on a WHIP endpoint. The resource
// has no representation, so it returns 2xx without content (RFC 9725 §4.1).
func (m *Module) handleWHIPEndpointGet(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

// handleWHEPEndpointGet answers GET and HEAD on a WHEP endpoint with the same
// status and headers: 200 without content, Content-Type application/sdp, and
// the WHEP discovery profile (draft-ietf-wish-whep-05 §4.1, §4.2, which
// requires the HEAD response to carry the headers a GET would return).
func (m *Module) handleWHEPEndpointGet(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Link", whepProfileLink)
	w.Header().Set("Content-Type", sdpContentType)
	w.WriteHeader(http.StatusOK)
}

// handleSessionGet answers GET and HEAD on a session URL without content.
func (m *Module) handleSessionGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := m.findSession(r.PathValue("id")); !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleOptions answers CORS preflight and advertises the media types each
// resource accepts. RFC 9725 §4.2 and draft-ietf-wish-whep-05 §4.4 describe
// the reply as "200 OK"; RFC 5789 §3.1 defines Accept-Patch.
func (m *Module) handleOptions(w http.ResponseWriter, r *http.Request) {
	switch path := r.URL.Path; {
	case strings.HasPrefix(path, "/webrtc/whip/"), strings.HasPrefix(path, "/webrtc/whep/"):
		w.Header().Set("Accept-Post", sdpContentType)
	case isSessionResourcePath(path):
		w.Header().Set("Accept-Patch", trickleICEContentType)
	}
	w.WriteHeader(http.StatusOK)
}

// isSessionResourcePath reports whether path names a session resource itself
// rather than a sub-resource such as its status.
func isSessionResourcePath(path string) bool {
	resource, ok := strings.CutPrefix(path, "/webrtc/session/")
	return ok && resource != "" && !strings.Contains(resource, "/")
}

// handlePatch applies trickle ICE candidates to a session. ICE restarts are
// not supported and are answered with 422, which RFC 9725 §4.3.1 requires
// from sessions that support only one of the two operations.
func (m *Module) handlePatch(w http.ResponseWriter, r *http.Request) {
	sess, ok := m.findSession(r.PathValue("id"))
	if !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case err == nil && mediaType == sdpContentType:
		// No server-sent counter-offer is ever pending (WHEP §4.5.1).
		http.Error(w, "no SDP answer is expected for this session", http.StatusUnprocessableEntity)
		return
	case err != nil || mediaType != trickleICEContentType:
		http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
		return
	}
	if !ifMatchAccepts(r.Header.Values("If-Match"), sess.etag) {
		http.Error(w, "entity-tag does not match the ICE session", http.StatusPreconditionFailed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTrickleFragmentBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "SDP fragment too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read SDP fragment", http.StatusBadRequest)
		return
	}
	frag, err := parseTrickleFragment(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var remoteSDP string
	if remote := sess.pc.RemoteDescription(); remote != nil {
		remoteSDP = remote.SDP
	}
	if ufrag, pwd := iceCredentials(remoteSDP); frag.restartsICE(ufrag, pwd) {
		// The existing ICE session stays up (RFC 9725 §4.3.3).
		http.Error(w, "ICE restart is not supported", http.StatusUnprocessableEntity)
		return
	}
	allowed := sess.claimTrickleCandidates(len(frag.candidates))
	for _, candidate := range frag.candidates[:allowed] {
		// Candidates with an unsupported transport or an unresolvable
		// address are discarded silently (RFC 9725 §4.3.2).
		if err := sess.pc.AddICECandidate(webrtc.ICECandidateInit{Candidate: candidate}); err != nil {
			slog.Debug("discarding trickle ICE candidate", "module", "webrtc", "session", sess.id, "error", err)
		}
	}
	if discarded := len(frag.candidates) - allowed; discarded > 0 {
		slog.Debug("trickle ICE candidate budget exhausted", "module", "webrtc", "session", sess.id, "discarded", discarded)
	}
	w.WriteHeader(http.StatusNoContent)
}

// ifMatchAccepts evaluates every If-Match field line with strong comparison.
// An absent header or "*" is accepted: sessions never restart ICE, so each
// one has exactly one ICE session to match. RFC 9725 §4.3.1 answers a missing
// entity-tag with 428; LiveForge deliberately accepts it so clients that send
// no If-Match keep trickling.
func ifMatchAccepts(headers []string, etag string) bool {
	present := false
	for _, header := range headers {
		for _, candidate := range strings.Split(header, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" {
				continue
			}
			present = true
			if candidate == "*" || candidate == etag {
				return true
			}
		}
	}
	return !present
}

// trickleFragment is the ICE content of an application/trickle-ice-sdpfrag
// body (RFC 8840).
type trickleFragment struct {
	ufrag      string
	pwd        string
	candidates []string
}

// restartsICE reports whether the fragment carries ICE credentials that differ
// from the current remote ones, which RFC 9725 §4.3.3 treats as a restart.
func (f trickleFragment) restartsICE(currentUfrag, currentPwd string) bool {
	if currentUfrag == "" {
		return false
	}
	return (f.ufrag != "" && f.ufrag != currentUfrag) || (f.pwd != "" && f.pwd != currentPwd)
}

// parseTrickleFragment validates an SDP fragment line by line. Every line must
// be an SDP <type>=<value> line; ICE credentials must be consistent; the
// candidate count is bounded.
func parseTrickleFragment(body []byte) (trickleFragment, error) {
	var frag trickleFragment
	lines := 0
	for _, raw := range strings.Split(string(body), "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			continue
		}
		lines++
		if len(line) < 2 || line[1] != '=' || line[0] < 'a' || line[0] > 'z' {
			return frag, errors.New("malformed SDP fragment line")
		}
		if line[0] != 'a' {
			continue
		}
		attr := line[2:]
		switch {
		case strings.HasPrefix(attr, "ice-ufrag:"):
			if err := setOnce(&frag.ufrag, strings.TrimPrefix(attr, "ice-ufrag:"), "ice-ufrag"); err != nil {
				return frag, err
			}
		case strings.HasPrefix(attr, "ice-pwd:"):
			if err := setOnce(&frag.pwd, strings.TrimPrefix(attr, "ice-pwd:"), "ice-pwd"); err != nil {
				return frag, err
			}
		case strings.HasPrefix(attr, "candidate:"):
			if len(frag.candidates) == maxTrickleCandidates {
				return frag, fmt.Errorf("SDP fragment exceeds %d candidates", maxTrickleCandidates)
			}
			if !validCandidateSyntax(strings.TrimPrefix(attr, "candidate:")) {
				// A fragment that cannot be parsed gets a 4xx (RFC 9725
				// §4.3.1); well-formed but unusable candidates are
				// discarded later instead.
				return frag, errors.New("malformed ICE candidate")
			}
			frag.candidates = append(frag.candidates, attr)
		}
	}
	if lines == 0 {
		return frag, errors.New("empty SDP fragment")
	}
	return frag, nil
}

// validCandidateSyntax checks the mandatory fields of an RFC 8839 §5.1
// candidate attribute value: foundation, component ID, transport, priority,
// connection address, port, "typ", and candidate type. The transport and type
// are tokens, so unknown values stay syntactically valid and are discarded by
// the ICE agent rather than rejected here. Extension attributes are not
// checked.
func validCandidateSyntax(value string) bool {
	fields := strings.Fields(value)
	// ABNF string literals such as "typ" are case-insensitive (RFC 5234 §2.3).
	if len(fields) < 8 || !strings.EqualFold(fields[6], "typ") {
		return false
	}
	foundation, component, transport, priority, address, port, candType := fields[0], fields[1], fields[2], fields[3], fields[4], fields[5], fields[7]
	if len(foundation) > 32 || !isICEChars(foundation) {
		return false
	}
	if c, err := strconv.ParseUint(component, 10, 16); err != nil || len(component) > 3 || c < 1 || c > 256 {
		return false
	}
	if _, err := strconv.ParseUint(priority, 10, 32); err != nil || len(priority) > 10 {
		return false
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil || len(port) > 5 {
		return false
	}
	return isToken(transport) && isToken(address) && isToken(candType)
}

// isICEChars reports whether s is 1*ice-char (ALPHA / DIGIT / "+" / "/").
func isICEChars(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '+', c == '/':
		default:
			return false
		}
	}
	return true
}

// isToken reports whether s is non-empty printable ASCII without spaces;
// strings.Fields already split on whitespace.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return true
}

func setOnce(field *string, value, name string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("empty %s", name)
	}
	if *field != "" && *field != value {
		return fmt.Errorf("conflicting %s values", name)
	}
	*field = value
	return nil
}

// iceCredentials returns the first ice-ufrag and ice-pwd of an SDP; with
// max-bundle every media section shares them.
func iceCredentials(sdp string) (ufrag, pwd string) {
	for _, raw := range strings.Split(sdp, "\n") {
		line := strings.TrimRight(raw, "\r")
		switch {
		case ufrag == "" && strings.HasPrefix(line, "a=ice-ufrag:"):
			ufrag = strings.TrimPrefix(line, "a=ice-ufrag:")
		case pwd == "" && strings.HasPrefix(line, "a=ice-pwd:"):
			pwd = strings.TrimPrefix(line, "a=ice-pwd:")
		}
		if ufrag != "" && pwd != "" {
			break
		}
	}
	return ufrag, pwd
}

// receiveOnlyWHEPOffer rewrites the sendrecv audio and video sections of a
// WHEP offer to recvonly. Players never send media to the endpoint, and pion
// would otherwise upgrade the sendonly transceivers to sendrecv while
// answering, but answers MUST be sendonly (draft-ietf-wish-whep-05 §4.3.6).
func receiveOnlyWHEPOffer(offerSDP string) string {
	var parsed sdp.SessionDescription
	if err := parsed.UnmarshalString(offerSDP); err != nil {
		return offerSDP
	}
	changed := false
	for _, md := range parsed.MediaDescriptions {
		if (md.MediaName.Media != "audio" && md.MediaName.Media != "video") || !mediaSectionActive(md) {
			continue
		}
		if sectionDirection(&parsed, md) != "sendrecv" {
			continue
		}
		md.Attributes = withMediaDirection(md.Attributes, "recvonly")
		changed = true
	}
	if !changed {
		return offerSDP
	}
	out, err := parsed.Marshal()
	if err != nil {
		return offerSDP
	}
	return string(out)
}

func isMediaDirection(key string) bool {
	switch key {
	case "sendrecv", "sendonly", "recvonly", "inactive":
		return true
	}
	return false
}

// mediaSectionActive reports whether pion negotiates a media section: a
// non-zero port, or port zero with a=bundle-only (RFC 9143 §7.2), which
// max-bundle offers use for every section after the first.
func mediaSectionActive(md *sdp.MediaDescription) bool {
	if md.MediaName.Port.Value != 0 {
		return true
	}
	_, bundleOnly := md.Attribute("bundle-only")
	return bundleOnly
}

// sectionDirection returns the direction pion applies to a media section: the
// first direction attribute of the section, then of the session, else
// sendrecv. Later duplicates are ignored, exactly as pion ignores them.
func sectionDirection(session *sdp.SessionDescription, md *sdp.MediaDescription) string {
	for _, attrs := range [][]sdp.Attribute{md.Attributes, session.Attributes} {
		for _, attr := range attrs {
			if isMediaDirection(attr.Key) {
				return attr.Key
			}
		}
	}
	return "sendrecv"
}

// withMediaDirection returns a copy of attrs with exactly one direction
// attribute, kept at the position of the first existing one.
func withMediaDirection(attrs []sdp.Attribute, direction string) []sdp.Attribute {
	out := make([]sdp.Attribute, 0, len(attrs)+1)
	placed := false
	for _, attr := range attrs {
		if !isMediaDirection(attr.Key) {
			out = append(out, attr)
			continue
		}
		if !placed {
			out = append(out, sdp.Attribute{Key: direction})
			placed = true
		}
	}
	if !placed {
		out = append(out, sdp.Attribute{Key: direction})
	}
	return out
}

// closesSession reports whether a PeerConnection state ends the session.
func closesSession(state webrtc.PeerConnectionState) bool {
	return state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed
}

// generationEnded reports whether admission failed because the publisher
// generation ended in the meantime, which WHEP answers like a stream that is
// not live.
func generationEnded(err error) bool {
	return errors.Is(err, core.ErrPublisherGenerationInactive) || errors.Is(err, core.ErrSimulcastGenerationEnded)
}

// rejectWHEPNotLive answers a WHEP offer for a stream without a usable live
// publisher (draft-ietf-wish-whep-05 §4.3.9).
func rejectWHEPNotLive(w http.ResponseWriter, message string) {
	w.Header().Set("Retry-After", whepRetryAfterSeconds)
	http.Error(w, message, http.StatusConflict)
}
