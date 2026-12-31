package api

import (
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/authtoken"
)

const (
	watchTokenBodyLimit   = 4 << 10
	watchTokenDefaultTTL  = 3600
	watchTokenMinTTL      = 30
	watchTokenMaxTTL      = 86400
	watchStreamKeyMaxLen  = 256
	watchTokenAction      = "subscribe"
	watchPageTemplateName = "watch"
	embedPageTemplateName = "embed"
)

//go:embed watch.html
var watchPageHTML string

//go:embed embed.html
var embedPageHTML string

var watchPageTemplates = template.Must(template.New(watchPageTemplateName).Parse(watchPageHTML))
var embedPageTemplates = template.Must(template.New(embedPageTemplateName).Parse(embedPageHTML))

// watchTokenRequest is the body accepted by POST /api/v1/watch/tokens.
type watchTokenRequest struct {
	StreamKey  string `json:"stream_key"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

// watchTokenResponse is returned by POST /api/v1/watch/tokens.
type watchTokenResponse struct {
	Token     string `json:"token"`
	StreamKey string `json:"stream_key"`
	Action    string `json:"action"`
	ExpiresAt string `json:"expires_at"`
	ExpiresIn int64  `json:"expires_in"`
}

// validStreamKey reports whether key is a safe, non-empty stream key. Stream
// keys become URL path segments on /watch and /embed pages and in media URLs,
// so empty segments, dot segments, whitespace, and control characters are
// rejected rather than normalized.
func validStreamKey(key string) bool {
	if key == "" || len(key) > watchStreamKeyMaxLen {
		return false
	}
	if strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return false
	}
	for _, r := range key {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		if r == '/' {
			continue
		}
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// streamKeyPath builds the URL path suffix for a stream key, escaping each
// segment independently so embedded slashes remain path separators.
func streamKeyPath(key string) string {
	segments := strings.Split(key, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

func subscribeAuthRequiresToken(s *core.Server) bool {
	if s == nil {
		return false
	}
	authCfg := s.Config().Auth
	if !authCfg.Enabled {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(authCfg.Subscribe.Mode)) {
	case "token", "token+callback":
		return true
	default:
		return false
	}
}

func decodeWatchTokenRequest(body io.Reader) (watchTokenRequest, error) {
	var req watchTokenRequest
	dec := json.NewDecoder(body)
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return req, err
		}
		return req, errors.New("invalid JSON body")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return req, errors.New("invalid JSON body")
	}
	return req, nil
}

func (h *Handlers) handleWatchToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, watchTokenBodyLimit)
	req, err := decodeWatchTokenRequest(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !validStreamKey(req.StreamKey) {
		writeError(w, http.StatusBadRequest, "stream_key must be a valid stream key such as live/demo")
		return
	}
	ttl := req.TTLSeconds
	if ttl == 0 {
		ttl = watchTokenDefaultTTL
	}
	if ttl < watchTokenMinTTL || ttl > watchTokenMaxTTL {
		writeError(w, http.StatusBadRequest, "ttl_seconds must be between 30 and 86400")
		return
	}

	authCfg := h.server.Config().Auth
	mode := strings.ToLower(strings.TrimSpace(authCfg.Subscribe.Mode))
	secret := strings.TrimSpace(authCfg.Subscribe.Token.Secret)
	if !authCfg.Enabled || (mode != "token" && mode != "token+callback") || secret == "" {
		writeError(w, http.StatusConflict, "viewer tokens require auth.enabled: true and auth.subscribe.mode token (or token+callback) with a non-empty auth.subscribe.token.secret")
		return
	}

	now := time.Now()
	expiresAt := now.Add(time.Duration(ttl) * time.Second)
	token, err := authtoken.Mint(secret, watchTokenAction, req.StreamKey, now, expiresAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to mint viewer token")
		return
	}
	writeJSON(w, http.StatusOK, watchTokenResponse{
		Token:     token,
		StreamKey: req.StreamKey,
		Action:    watchTokenAction,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
		ExpiresIn: ttl,
	})
}

// playerPageConfig is embedded as JSON in /watch and /embed pages and consumed
// by the official liveforge-player.js bundle.
type playerPageConfig struct {
	StreamKey       string            `json:"streamKey"`
	Mode            string            `json:"mode"`
	Endpoints       map[string]string `json:"endpoints,omitempty"`
	EndpointSchemes map[string]string `json:"endpointSchemes,omitempty"`
	AuthRequired    bool              `json:"authRequired"`
	QoEEndpoint     string            `json:"qoeEndpoint"`
	SimulcastLayers []string          `json:"simulcastLayers,omitempty"`
	AIGC            *core.AIGCState   `json:"aigc,omitempty"`
}

type playerPageData struct {
	Title      string
	StreamKey  string
	EmbedPath  string
	ConfigJSON template.JS
	// Chat shows the viewer chat panel on the watch page; ChatSigned tells
	// the page that joining needs a chat_token.
	Chat       bool
	ChatSigned bool
}

// chatPageProvider is implemented by the chat module.
type chatPageProvider interface {
	ChatPageConfig(streamKey string) (enabled, signed bool)
}

func (h *Handlers) playerPageData(streamKey, mode string) (playerPageData, error) {
	info := buildServerInfo(h.server)
	endpoints := make(map[string]string)
	schemes := make(map[string]string)
	for _, name := range []string{"http", "webrtc"} {
		if value, ok := info.Endpoints[name]; ok {
			endpoints[name] = value
		}
		if value, ok := info.EndpointSchemes[name]; ok {
			schemes[name] = value
		}
	}
	cfg := playerPageConfig{
		StreamKey:       streamKey,
		Mode:            mode,
		Endpoints:       endpoints,
		EndpointSchemes: schemes,
		AuthRequired:    subscribeAuthRequiresToken(h.server),
		QoEEndpoint:     "/api/v1/qoe",
	}
	if stream, ok := h.server.StreamHub().Find(streamKey); ok {
		cfg.AIGC = stream.AIGCState()
		if family := stream.Simulcast(); family != nil && family.Active() {
			cfg.SimulcastLayers = family.LayerRIDs()
		}
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return playerPageData{}, err
	}
	data := playerPageData{
		Title:      streamKey,
		StreamKey:  streamKey,
		ConfigJSON: template.JS(encoded), // #nosec G203 -- json.Marshal escapes <, >, and & so the payload cannot close the script element.
	}
	if mode == "watch" {
		data.EmbedPath = "/embed/" + streamKeyPath(streamKey)
		if chat, ok := h.server.ModuleByName("chat").(chatPageProvider); ok {
			data.Chat, data.ChatSigned = chat.ChatPageConfig(streamKey)
		}
	}
	return data, nil
}

func writePlayerPage(w http.ResponseWriter, tpl *template.Template, data playerPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	if err := tpl.Execute(w, data); err != nil {
		http.Error(w, "failed to render player page", http.StatusInternalServerError)
	}
}

func (h *Handlers) servePlayerPage(w http.ResponseWriter, r *http.Request, mode string, tpl *template.Template) {
	streamKey := r.PathValue("key")
	if !validStreamKey(streamKey) {
		http.Error(w, "invalid stream key", http.StatusBadRequest)
		return
	}
	data, err := h.playerPageData(streamKey, mode)
	if err != nil {
		http.Error(w, "failed to render player page", http.StatusInternalServerError)
		return
	}
	writePlayerPage(w, tpl, data)
}

func (h *Handlers) handleWatchPage(w http.ResponseWriter, r *http.Request) {
	h.servePlayerPage(w, r, "watch", watchPageTemplates)
}

func (h *Handlers) handleEmbedPage(w http.ResponseWriter, r *http.Request) {
	h.servePlayerPage(w, r, "embed", embedPageTemplates)
}
