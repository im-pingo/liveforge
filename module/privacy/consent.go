package privacy

import (
	"errors"
	"strings"

	"github.com/im-pingo/liveforge/core"
)

var (
	errInvalidStreamKey      = errors.New("stream key must be 1-256 bytes")
	errInvalidConsentStatus  = errors.New("status must be granted or denied")
	errInvalidConsentPurpose = errors.New("purposes may only contain analyze, transcript, or recording")
	errConsentNote           = errors.New("note must not exceed 512 bytes")
	errConsentLimit          = errors.New("consent record limit reached")
)

// ConsentAllowed implements core.ConsentService. A missing explicit record
// resolves to the configured consent default.
func (m *Module) ConsentAllowed(streamKey string, purpose core.ConsentPurpose) bool {
	if !m.enabled() {
		return true
	}
	streamKey = strings.TrimSpace(streamKey)
	m.mu.Lock()
	entry, ok := m.records[streamKey]
	m.mu.Unlock()
	if !ok {
		return m.consentDefault() != "deny"
	}
	if entry.status != core.ConsentStatusGranted {
		return false
	}
	if len(entry.purposes) == 0 {
		return true
	}
	for _, granted := range entry.purposes {
		if granted == string(purpose) {
			return true
		}
	}
	return false
}

// ConsentRecord implements core.ConsentService. Without an explicit record the
// returned view carries Default=true and the configured fallback decision.
func (m *Module) ConsentRecord(streamKey string) core.ConsentRecord {
	streamKey = strings.TrimSpace(streamKey)
	m.mu.Lock()
	entry, ok := m.records[streamKey]
	m.mu.Unlock()
	if !ok {
		status := core.ConsentStatusGranted
		if m.consentDefault() == "deny" {
			status = core.ConsentStatusDenied
		}
		return core.ConsentRecord{StreamKey: streamKey, Status: status, Purposes: []string{}, Default: true}
	}
	return core.ConsentRecord{
		StreamKey: streamKey,
		Status:    entry.status,
		Purposes:  append([]string{}, entry.purposes...),
		UpdatedAt: entry.updatedAt,
		UpdatedBy: entry.updatedBy,
		Note:      entry.note,
	}
}

// SetConsent records a decision. An empty purpose list covers all purposes.
// Denials always store no granted purposes.
func (m *Module) SetConsent(streamKey, status string, purposes []string, note, operator string) (core.ConsentRecord, error) {
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" || len(streamKey) > maxStreamKeyBytes {
		return core.ConsentRecord{}, errInvalidStreamKey
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status != core.ConsentStatusGranted && status != core.ConsentStatusDenied {
		return core.ConsentRecord{}, errInvalidConsentStatus
	}
	normalized := make([]string, 0, len(purposes))
	seen := make(map[string]bool, len(purposes))
	for _, raw := range purposes {
		purpose := strings.ToLower(strings.TrimSpace(raw))
		if !core.ValidConsentPurpose(core.ConsentPurpose(purpose)) {
			return core.ConsentRecord{}, errInvalidConsentPurpose
		}
		if seen[purpose] {
			continue
		}
		seen[purpose] = true
		normalized = append(normalized, purpose)
	}
	if status == core.ConsentStatusDenied {
		normalized = nil
	}
	note = strings.TrimSpace(note)
	if len(note) > maxConsentNoteBytes {
		return core.ConsentRecord{}, errConsentNote
	}
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "api"
	}
	now := m.now().UTC()
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	m.pruneExpired()
	m.mu.Lock()
	_, exists := m.records[streamKey]
	atLimit := !exists && len(m.records) >= maxConsentRecords
	m.mu.Unlock()
	if atLimit {
		return core.ConsentRecord{}, errConsentLimit
	}
	entry := consentEntry{
		status:    status,
		purposes:  normalized,
		updatedAt: now,
		updatedBy: operator,
		note:      note,
	}
	// Persist before publishing the decision so a failed write never makes a
	// grant or a withdrawal look stored when a restart would lose it.
	if err := m.persistEntry(streamKey, entry); err != nil {
		return core.ConsentRecord{}, err
	}
	m.mu.Lock()
	m.records[streamKey] = entry
	m.mu.Unlock()
	return m.ConsentRecord(streamKey), nil
}

// WithdrawConsent records a denial for every purpose. The record is kept so a
// later module restart cannot silently restore the configured default.
func (m *Module) WithdrawConsent(streamKey, note, operator string) (core.ConsentRecord, error) {
	return m.SetConsent(streamKey, core.ConsentStatusDenied, nil, note, operator)
}
