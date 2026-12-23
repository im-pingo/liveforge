package httpstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/fmp4"
)

const (
	defaultMetadataMaxEvents           = 256
	defaultMetadataMaxEventBytes       = 4096
	defaultMetadataMaxEventsPerRequest = 32
	defaultEmsgScheme                  = "urn:liveforge:metadata"
	maxMetadataStreams                 = 1024
	maxMetadataEventDuration           = 10 * time.Minute
	maxMetadataRequestBytes            = 1 << 20
	maxMetadataSchemeBytes             = 256
	maxMetadataValueBytes              = 256
	// metadataEventTTL bounds how long events wait for a segmenter. Events far
	// behind live are never attached to a segment, so keeping them longer only
	// wastes memory.
	metadataEventTTL = 5 * time.Minute
)

// TimedMetadataEvent is one event pushed toward fMP4 segments. Times are in
// the stream's media DTS domain (milliseconds), matching the analyze module's
// dts_ms and the subtitle cue domain.
type TimedMetadataEvent struct {
	TimeMS      int64           `json:"time_ms"`
	DurationMS  int64           `json:"duration_ms,omitempty"`
	SchemeIDURI string          `json:"scheme_id_uri,omitempty"`
	Value       string          `json:"value,omitempty"`
	ID          uint32          `json:"id,omitempty"`
	Data        json.RawMessage `json:"data,omitempty"`
}

type timedEvent struct {
	fmp4.Emsg
	addedAt time.Time
}

type metadataTrack struct {
	mu     sync.Mutex
	events []timedEvent
	nextID uint32
}

// metadataRegistry bounds event memory per stream and the number of tracked
// streams. Events are reset when a new publisher generation starts and
// removed when a stream is destroyed.
type metadataRegistry struct {
	mu     sync.Mutex
	tracks map[string]*metadataTrack
	order  []string
}

func newMetadataRegistry() *metadataRegistry {
	return &metadataRegistry{tracks: make(map[string]*metadataTrack)}
}

func (r *metadataRegistry) track(streamKey string) *metadataTrack {
	r.mu.Lock()
	defer r.mu.Unlock()
	if track, ok := r.tracks[streamKey]; ok {
		return track
	}
	if len(r.tracks) >= maxMetadataStreams {
		oldest := r.order[0]
		delete(r.tracks, oldest)
		r.order = r.order[1:]
	}
	track := &metadataTrack{}
	r.tracks[streamKey] = track
	r.order = append(r.order, streamKey)
	return track
}

func (r *metadataRegistry) lookup(streamKey string) *metadataTrack {
	r.mu.Lock()
	track := r.tracks[streamKey]
	r.mu.Unlock()
	return track
}

func (r *metadataRegistry) add(streamKey string, events []TimedMetadataEvent, maxEvents int, now time.Time) ([]TimedMetadataEvent, int) {
	track := r.track(streamKey)
	track.mu.Lock()
	defer track.mu.Unlock()
	added := make([]TimedMetadataEvent, 0, len(events))
	for _, ev := range events {
		id := ev.ID
		if id == 0 {
			track.nextID++
			if track.nextID == 0 {
				track.nextID = 1
			}
			id = track.nextID
		}
		track.events = append(track.events, timedEvent{
			Emsg: fmp4.Emsg{
				SchemeIDURI: ev.SchemeIDURI,
				Value:       ev.Value,
				TimeMS:      ev.TimeMS,
				DurationMS:  ev.DurationMS,
				ID:          id,
				Data:        append([]byte(nil), ev.Data...),
			},
			addedAt: now,
		})
		added = append(added, TimedMetadataEvent{
			TimeMS:      ev.TimeMS,
			DurationMS:  ev.DurationMS,
			SchemeIDURI: ev.SchemeIDURI,
			Value:       ev.Value,
			ID:          id,
			Data:        append(json.RawMessage(nil), ev.Data...),
		})
	}
	sort.SliceStable(track.events, func(i, j int) bool {
		return track.events[i].TimeMS < track.events[j].TimeMS
	})
	track.pruneLocked(now, maxEvents)
	return added, len(track.events)
}

// pruneLocked drops expired events and enforces the per-stream count bound.
func (t *metadataTrack) pruneLocked(now time.Time, maxEvents int) {
	cutoff := now.Add(-metadataEventTTL)
	kept := t.events[:0]
	for _, ev := range t.events {
		if ev.addedAt.Before(cutoff) {
			continue
		}
		kept = append(kept, ev)
	}
	t.events = kept
	if maxEvents > 0 && len(t.events) > maxEvents {
		t.events = append([]timedEvent(nil), t.events[len(t.events)-maxEvents:]...)
	}
}

// eventsBetween returns the events whose start falls in [startMS, endMS).
func (r *metadataRegistry) eventsBetween(streamKey string, startMS, endMS int64) []fmp4.Emsg {
	if endMS <= startMS {
		return nil
	}
	track := r.lookup(streamKey)
	if track == nil {
		return nil
	}
	track.mu.Lock()
	defer track.mu.Unlock()
	track.pruneLocked(time.Now(), 0)
	var out []fmp4.Emsg
	for _, ev := range track.events {
		if ev.TimeMS >= startMS && ev.TimeMS < endMS {
			out = append(out, ev.Emsg)
		}
	}
	return out
}

func (r *metadataRegistry) snapshot(streamKey string) []TimedMetadataEvent {
	track := r.lookup(streamKey)
	if track == nil {
		return nil
	}
	track.mu.Lock()
	defer track.mu.Unlock()
	track.pruneLocked(time.Now(), 0)
	out := make([]TimedMetadataEvent, 0, len(track.events))
	for _, ev := range track.events {
		out = append(out, TimedMetadataEvent{
			TimeMS:      ev.TimeMS,
			DurationMS:  ev.DurationMS,
			SchemeIDURI: ev.SchemeIDURI,
			Value:       ev.Value,
			ID:          ev.ID,
			Data:        append(json.RawMessage(nil), ev.Data...),
		})
	}
	return out
}

func (r *metadataRegistry) clear(streamKey string) {
	r.mu.Lock()
	delete(r.tracks, streamKey)
	r.order = removeMetadataKey(r.order, streamKey)
	r.mu.Unlock()
}

func removeMetadataKey(keys []string, target string) []string {
	for i, key := range keys {
		if key == target {
			return append(keys[:i], keys[i+1:]...)
		}
	}
	return keys
}

// validateTimedMetadataEvents bounds and normalizes a posted event batch.
func validateTimedMetadataEvents(events []TimedMetadataEvent, cfg config.HLSMetadataConfig) ([]TimedMetadataEvent, error) {
	limit := cfg.MaxEventsPerRequest
	if limit <= 0 {
		limit = defaultMetadataMaxEventsPerRequest
	}
	if len(events) == 0 {
		return nil, errors.New("events must not be empty")
	}
	if len(events) > limit {
		return nil, fmt.Errorf("events must contain at most %d entries", limit)
	}
	maxBytes := cfg.MaxEventBytes
	if maxBytes <= 0 {
		maxBytes = defaultMetadataMaxEventBytes
	}
	out := make([]TimedMetadataEvent, 0, len(events))
	for i, ev := range events {
		if ev.TimeMS < 0 {
			return nil, fmt.Errorf("events[%d].time_ms must not be negative", i)
		}
		if ev.DurationMS < 0 {
			return nil, fmt.Errorf("events[%d].duration_ms must not be negative", i)
		}
		if ev.DurationMS > maxMetadataEventDuration.Milliseconds() {
			return nil, fmt.Errorf("events[%d].duration_ms must not exceed %s", i, maxMetadataEventDuration)
		}
		scheme := strings.TrimSpace(ev.SchemeIDURI)
		if scheme == "" {
			scheme = defaultEmsgScheme
		}
		if len(scheme) > maxMetadataSchemeBytes {
			return nil, fmt.Errorf("events[%d].scheme_id_uri must not exceed %d bytes", i, maxMetadataSchemeBytes)
		}
		if !utf8.ValidString(scheme) || strings.IndexByte(scheme, 0) >= 0 {
			return nil, fmt.Errorf("events[%d].scheme_id_uri must be valid UTF-8 without NUL", i)
		}
		value := strings.TrimSpace(ev.Value)
		if len(value) > maxMetadataValueBytes {
			return nil, fmt.Errorf("events[%d].value must not exceed %d bytes", i, maxMetadataValueBytes)
		}
		if !utf8.ValidString(value) || strings.IndexByte(value, 0) >= 0 {
			return nil, fmt.Errorf("events[%d].value must be valid UTF-8 without NUL", i)
		}
		data := ev.Data
		if len(data) > maxBytes {
			return nil, fmt.Errorf("events[%d].data must not exceed %d bytes", i, maxBytes)
		}
		if len(data) > 0 && !json.Valid(data) {
			return nil, fmt.Errorf("events[%d].data must be valid JSON", i)
		}
		out = append(out, TimedMetadataEvent{
			TimeMS:      ev.TimeMS,
			DurationMS:  ev.DurationMS,
			SchemeIDURI: scheme,
			Value:       value,
			ID:          ev.ID,
			Data:        append(json.RawMessage(nil), data...),
		})
	}
	return out, nil
}

// timedEventsBetween tolerates modules constructed without NewModule (tests
// and embedders), matching the subtitle registry guards.
func (m *Module) timedEventsBetween(streamKey string, startMS, endMS int64) []fmp4.Emsg {
	var events []fmp4.Emsg
	if m.metadata != nil {
		events = m.metadata.eventsBetween(streamKey, startMS, endMS)
	}
	if m.server != nil {
		if stream, ok := m.server.StreamHub().Find(streamKey); ok {
			events = append(events, aigcEmsgBetween(stream.AIGCState(), startMS, endMS)...)
		}
	}
	return events
}

// rebaseEventTimes shifts emsg times by base so they match a media timeline
// that was rebased to start at zero. Events before the base are dropped.
func rebaseEventTimes(events []fmp4.Emsg, base int64) []fmp4.Emsg {
	if len(events) == 0 || base <= 0 {
		return events
	}
	out := make([]fmp4.Emsg, 0, len(events))
	for _, ev := range events {
		if ev.TimeMS < base {
			continue
		}
		ev.TimeMS -= base
		out = append(out, ev)
	}
	return out
}

// frameDTSRange returns the first and last media DTS of a frame set, ignoring
// sequence headers and nil entries.
func frameDTSRange(frames []*avframe.AVFrame) (int64, int64, bool) {
	var first, last int64
	ok := false
	for _, f := range frames {
		if f == nil || f.FrameType == avframe.FrameTypeSequenceHeader {
			continue
		}
		if !ok || f.DTS < first {
			first = f.DTS
		}
		if !ok || f.DTS > last {
			last = f.DTS
		}
		ok = true
	}
	return first, last, ok
}

// emitMetadataEvent publishes accepted events on the shared bus for in-band
// consumers such as the WebRTC DataChannel fan-out. Synchronous dispatch is
// intentional: consumers only enqueue in memory, and per-request ordering is
// preserved.
func (m *Module) emitMetadataEvent(streamKey string, events []TimedMetadataEvent) {
	if m.server == nil || len(events) == 0 {
		return
	}
	payload := make([]core.MetadataEvent, 0, len(events))
	for _, ev := range events {
		payload = append(payload, core.MetadataEvent{
			TimeMS:      ev.TimeMS,
			DurationMS:  ev.DurationMS,
			SchemeIDURI: ev.SchemeIDURI,
			Value:       ev.Value,
			ID:          ev.ID,
			Data:        append([]byte(nil), ev.Data...),
		})
	}
	_ = m.server.GetEventBus().EmitSync(core.EventMetadata, &core.EventContext{
		StreamKey: streamKey,
		Extra:     map[string]any{core.MetadataEventsExtraKey: payload},
	})
}

func (m *Module) metadataConfig() config.HLSMetadataConfig {
	if m.server == nil {
		return config.HLSMetadataConfig{}
	}
	return m.server.Config().HTTP.Metadata
}

func (m *Module) metadataStream(w http.ResponseWriter, r *http.Request, requirePublishing bool) (string, bool) {
	streamKey := strings.TrimPrefix(r.PathValue("stream_key"), "/")
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "missing stream key"})
		return "", false
	}
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found {
		writeSubtitleJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return "", false
	}
	if requirePublishing && stream.State() != core.StreamStatePublishing {
		writeSubtitleJSON(w, http.StatusConflict, map[string]string{"error": "stream is not publishing"})
		return "", false
	}
	return streamKey, true
}

func (m *Module) handleMetadataIngest(w http.ResponseWriter, r *http.Request) {
	cfg := m.metadataConfig()
	if !cfg.Enabled {
		writeSubtitleJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "timed metadata is disabled"})
		return
	}
	streamKey, ok := m.metadataStream(w, r, true)
	if !ok {
		return
	}
	limit := int64(cfg.MaxEventsPerRequest) * int64(cfg.MaxEventBytes+512)
	if limit < 64<<10 {
		limit = 64 << 10
	}
	if limit > maxMetadataRequestBytes {
		limit = maxMetadataRequestBytes
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	var request struct {
		Events []TimedMetadataEvent `json:"events"`
	}
	if err := decoder.Decode(&request); err != nil {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid metadata request body"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid metadata request body"})
		return
	}
	events, err := validateTimedMetadataEvents(request.Events, cfg)
	if err != nil {
		writeSubtitleJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	added, total := m.metadata.add(streamKey, events, cfg.MaxEvents, time.Now())
	m.emitMetadataEvent(streamKey, added)
	writeSubtitleJSON(w, http.StatusOK, map[string]any{"accepted": len(events), "total": total})
}

func (m *Module) handleMetadataClear(w http.ResponseWriter, r *http.Request) {
	cfg := m.metadataConfig()
	if !cfg.Enabled {
		writeSubtitleJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "timed metadata is disabled"})
		return
	}
	streamKey, ok := m.metadataStream(w, r, false)
	if !ok {
		return
	}
	m.metadata.clear(streamKey)
	writeSubtitleJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

func (m *Module) handleMetadataList(w http.ResponseWriter, r *http.Request) {
	cfg := m.metadataConfig()
	if !cfg.Enabled {
		writeSubtitleJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "timed metadata is disabled"})
		return
	}
	streamKey, ok := m.metadataStream(w, r, false)
	if !ok {
		return
	}
	events := m.metadata.snapshot(streamKey)
	if events == nil {
		events = []TimedMetadataEvent{}
	}
	writeSubtitleJSON(w, http.StatusOK, map[string]any{"stream_key": streamKey, "events": events})
}
