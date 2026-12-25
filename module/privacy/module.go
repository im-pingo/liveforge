package privacy

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/docstore"
)

const (
	apiPrefix           = "/api/v1/privacy"
	maxConsentRecords   = 4096
	maxConsentNoteBytes = 512
	maxStreamKeyBytes   = 256
	maxConsentBodyBytes = 4 << 10
)

// Module applies bounded PII redaction to stored text and answers per-stream
// consent questions for AI processing. It never touches media.
type Module struct {
	server   *core.Server
	cfg      atomic.Pointer[config.PrivacyConfig]
	redactor atomic.Pointer[redactor]

	mu      sync.Mutex
	records map[string]consentEntry
	now     func() time.Time

	// store is the optional durable consent registry, set once in Init.
	store       docstore.Store
	persistCfg  config.PersistConfig
	persistMu   sync.Mutex
	restored    int
	expired     atomic.Uint64
	lastPersist atomic.Value
}

type consentEntry struct {
	status    string
	purposes  []string
	updatedAt time.Time
	updatedBy string
	note      string
}

// NewModule creates a privacy module. It is inert until Init loads an enabled
// privacy section.
func NewModule() *Module {
	m := &Module{records: make(map[string]consentEntry), now: time.Now}
	m.lastPersist.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "privacy" }

// Init compiles the redaction patterns, prepares the consent registry, and
// registers the management endpoints.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Privacy
	m.cfg.Store(&cfg)
	red, err := compileRedactor(cfg)
	if err != nil {
		return err
	}
	m.redactor.Store(red)
	m.mu.Lock()
	if m.records == nil {
		m.records = make(map[string]consentEntry)
	}
	m.mu.Unlock()
	if cfg.Enabled && cfg.Consent.Persist.Enabled {
		if err := m.openPersist(s, cfg.Consent.Persist); err != nil {
			return err
		}
	}
	registerAPI(s, m)
	if cfg.Enabled {
		slog.Info("enabled", "module", "privacy",
			"patterns", len(cfg.Redaction.Patterns), "custom_patterns", len(cfg.Redaction.Custom),
			"consent_default", config.PrivacyConsentDefault(cfg.Consent),
			"persist", m.persistCfg.Enabled, "backend", m.persistBackend(), "restored", m.restored)
	} else {
		slog.Info("disabled", "module", "privacy")
	}
	return nil
}

// Hooks returns no event hooks. Redaction and consent are query-time services
// resolved by the modules that store text or start AI work.
func (m *Module) Hooks() []core.HookRegistration { return nil }

// PrepareReload recompiles redaction patterns before any state is committed.
// Consent records survive a reload.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().Privacy
	red, err := compileRedactor(cfg)
	if err != nil {
		return nil, err
	}
	return func() {
		m.cfg.Store(&cfg)
		m.redactor.Store(red)
	}, nil
}

// OnReload applies redaction and consent-default changes. The enabled flag is a
// restart setting.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close releases the module state, including the durable consent store.
func (m *Module) Close() error {
	if m.store != nil {
		return m.store.Close()
	}
	return nil
}

func (m *Module) enabled() bool {
	cfg := m.cfg.Load()
	return cfg != nil && cfg.Enabled
}

func (m *Module) consentDefault() string {
	cfg := m.cfg.Load()
	if cfg == nil {
		return "allow"
	}
	return config.PrivacyConsentDefault(cfg.Consent)
}

// Redact implements core.TextRedactor. With redaction disabled or unconfigured
// the text is returned unchanged.
func (m *Module) Redact(text string) (string, int) {
	red := m.redactor.Load()
	if red == nil {
		return text, 0
	}
	return red.Redact(text)
}

// Status is the bounded operator view of the privacy controls.
type Status struct {
	Enabled          bool          `json:"enabled"`
	RedactionEnabled bool          `json:"redaction_enabled"`
	Patterns         []string      `json:"patterns"`
	CustomPatterns   int           `json:"custom_patterns"`
	ConsentDefault   string        `json:"consent_default"`
	ConsentRecords   int           `json:"consent_records"`
	Persist          PersistStatus `json:"persist"`
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{ConsentDefault: "allow", Patterns: []string{}}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.RedactionEnabled = cfg.Redaction.Enabled
		st.Patterns = append(st.Patterns, cfg.Redaction.Patterns...)
		st.CustomPatterns = len(cfg.Redaction.Custom)
		st.ConsentDefault = config.PrivacyConsentDefault(cfg.Consent)
	}
	m.mu.Lock()
	st.ConsentRecords = len(m.records)
	m.mu.Unlock()
	st.Persist = m.persistStatus()
	return st
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
