// Package aigc implements stream-level AIGC (AI-generated content) labeling.
// Declarations come from publish parameters or the management API and drive
// implicit SEI labels injected by core.Stream; inbound labels published by the
// broadcaster are parsed by core and exposed through the same state.
package aigc

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const apiPrefix = "/api/v1/aigc"

const (
	maxStreamKeyBytes   = 256
	maxDeclareBodyBytes = 4 << 10
)

// Publish parameter names accepted on EventPublish when publish_params is on.
// aigc=1 activates the declaration; the aigc_* fields carry the label.
const (
	paramAIGC              = "aigc"
	paramLabel             = "aigc_label"
	paramGenerator         = "aigc_generator"
	paramProvider          = "aigc_provider"
	paramContentID         = "aigc_content_id"
	paramTemplate          = "aigc_template"
	paramDisclosure        = "aigc_disclosure"
	paramContentProducer   = "aigc_content_producer"
	paramProduceID         = "aigc_produce_id"
	paramReservedCode1     = "aigc_reserved_code1"
	paramContentPropagator = "aigc_content_propagator"
	paramPropagateID       = "aigc_propagate_id"
	paramReservedCode2     = "aigc_reserved_code2"
)

// Module owns the AIGC labeling configuration, publish parameter parsing and
// management endpoints. Media stays in core.Stream; the module never decodes.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.AIGCConfig]
}

// NewModule creates an AIGC module. It is inert until Init loads an enabled
// aigc section.
func NewModule() *Module { return &Module{} }

// Name returns the module name.
func (m *Module) Name() string { return "aigc" }

// Init stores the configuration and registers the management endpoints.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().AIGC
	m.cfg.Store(&cfg)
	registerAPI(s, m)
	if cfg.Enabled {
		slog.Info("enabled", "module", "aigc", "pattern", cfg.StreamPattern,
			"implicit_sei", cfg.ImplicitSEI, "sei_interval", cfg.SEIInterval,
			"publish_params", cfg.PublishParams, "format", core.NormalizeAIGCFormat(cfg.Format))
	} else {
		slog.Info("disabled", "module", "aigc")
	}
	return nil
}

// Hooks applies publish-parameter declarations and clears the stream label
// when the publishing generation ends.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{Event: core.EventPublish, Mode: core.HookAsync, Priority: 100, Consumer: "aigc", Handler: m.onPublish},
		{Event: core.EventPublishStop, Mode: core.HookAsync, Priority: 100, Consumer: "aigc", Handler: m.onPublishStop},
	}
}

func (m *Module) onPublish(ctx *core.EventContext) error {
	cfg := m.activeConfig()
	if cfg == nil || !cfg.Enabled || !cfg.PublishParams {
		return nil
	}
	if !matchStreamPattern(cfg.StreamPattern, ctx.StreamKey) {
		return nil
	}
	meta, ok := parsePublishParams(ctx.Params)
	if !ok {
		return nil
	}
	stream, ok := m.server.StreamHub().Find(ctx.StreamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return nil
	}
	stream.SetAIGCWithFormat(meta, core.AIGCDeclaredByPublish, injectionInterval(cfg), cfg.Format)
	stream.EmitAIGCChange(core.AIGCDeclaredByPublish)
	return nil
}

func (m *Module) onPublishStop(ctx *core.EventContext) error {
	stream, ok := m.server.StreamHub().Find(ctx.StreamKey)
	if !ok {
		return nil
	}
	stream.ClearAIGCForPublisher(ctx.PublisherGeneration)
	return nil
}

// PrepareReload stages hot-reloadable AIGC settings.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().AIGC
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies hot-reloadable AIGC settings. The enabled flag is a restart
// setting.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close releases the module state.
func (m *Module) Close() error { return nil }

func (m *Module) activeConfig() *config.AIGCConfig {
	return m.cfg.Load()
}

// injectionInterval returns the SEI injection interval for declarations. A
// negative interval disables injection while keeping the declaration visible.
func injectionInterval(cfg *config.AIGCConfig) time.Duration {
	if cfg == nil || !cfg.ImplicitSEI {
		return -1
	}
	if cfg.SEIInterval <= 0 {
		return 2 * time.Second
	}
	return cfg.SEIInterval
}

// parsePublishParams extracts an AIGC declaration from publish parameters.
// Parameter names are matched case-insensitively. A present aigc flag with a
// falsy value suppresses the declaration; the aigc_* fields alone also form a
// declaration.
func parsePublishParams(params map[string]string) (*core.AIGCMetadata, bool) {
	if len(params) == 0 {
		return nil, false
	}
	var meta core.AIGCMetadata
	var flagSet, flagValue bool
	for key, value := range params {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case paramAIGC:
			flagSet = true
			flagValue = truthyParam(value)
		case paramLabel:
			meta.Label = value
		case paramGenerator:
			meta.Generator = value
		case paramProvider:
			meta.Provider = value
		case paramContentID:
			meta.ContentID = value
		case paramTemplate:
			meta.Template = value
		case paramDisclosure:
			meta.Disclosure = value
		case paramContentProducer:
			meta.GB45438.ContentProducer = value
		case paramProduceID:
			meta.GB45438.ProduceID = value
		case paramReservedCode1:
			meta.GB45438.ReservedCode1 = value
		case paramContentPropagator:
			meta.GB45438.ContentPropagator = value
		case paramPropagateID:
			meta.GB45438.PropagateID = value
		case paramReservedCode2:
			meta.GB45438.ReservedCode2 = value
		}
	}
	if flagSet && !flagValue {
		return nil, false
	}
	if strings.TrimSpace(meta.Template) != "" {
		if !ApplyTemplate(&meta) {
			meta.Template = ""
		}
	}
	hasFields := strings.TrimSpace(meta.Label) != "" || strings.TrimSpace(meta.Generator) != "" ||
		strings.TrimSpace(meta.Provider) != "" || strings.TrimSpace(meta.ContentID) != "" ||
		strings.TrimSpace(meta.Template) != "" || strings.TrimSpace(meta.Disclosure) != "" ||
		meta.GB45438 != (core.AIGCGB45438Override{})
	if !flagSet && !hasFields {
		return nil, false
	}
	return &meta, true
}

func truthyParam(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func matchStreamPattern(pattern, streamKey string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, streamKey)
	return err == nil && matched
}

// Status is the bounded operator view of the AIGC labeling module.
type Status struct {
	Enabled         bool          `json:"enabled"`
	StreamPattern   string        `json:"stream_pattern"`
	ImplicitSEI     bool          `json:"implicit_sei"`
	SEIInterval     time.Duration `json:"sei_interval"`
	PublishParams   bool          `json:"publish_params"`
	Format          string        `json:"format"`
	DeclaredStreams int           `json:"declared_streams"`
	InboundStreams  int           `json:"inbound_streams"`
	C2PAStreams     int           `json:"c2pa_streams"`
	InjectedTotal   uint64        `json:"injected_total"`
	Streams         []StreamAIGC  `json:"streams"`
}

// StreamAIGC pairs a stream key with its AIGC state.
type StreamAIGC struct {
	StreamKey string          `json:"stream_key"`
	AIGC      *core.AIGCState `json:"aigc"`
}

func (m *Module) status() Status {
	cfg := m.activeConfig()
	st := Status{Streams: []StreamAIGC{}}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.StreamPattern = cfg.StreamPattern
		st.ImplicitSEI = cfg.ImplicitSEI
		st.SEIInterval = cfg.SEIInterval
		st.PublishParams = cfg.PublishParams
		st.Format = core.NormalizeAIGCFormat(cfg.Format)
	}
	if m.server == nil {
		return st
	}
	hub := m.server.StreamHub()
	for _, key := range hub.Keys() {
		stream, ok := hub.Find(key)
		if !ok {
			continue
		}
		state := stream.AIGCState()
		if state == nil {
			continue
		}
		if state.Declared != nil {
			st.DeclaredStreams++
		}
		if state.Inbound != nil {
			st.InboundStreams++
		}
		if state.InboundC2PA {
			st.C2PAStreams++
		}
		st.InjectedTotal += state.Injected
		st.Streams = append(st.Streams, StreamAIGC{StreamKey: key, AIGC: state})
	}
	return st
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
