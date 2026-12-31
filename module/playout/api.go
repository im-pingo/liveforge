package playout

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
)

// EPGResponse is the /api/v1/playout/epg response.
type EPGResponse struct {
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Truncated bool      `json:"truncated"`
	Programs  []Program `json:"programs"`
}

// registerAPI binds the playout endpoints. EPG reads are stream reads;
// start, stop, and switch are audited control operations.
func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/epg",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleEPG)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/epg.xml",
		core.WithAPIPermission("streams:read", http.HandlerFunc(m.handleEPGXML)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/channels/{name}/start",
		core.WithAPIPermission("playout:control", http.HandlerFunc(m.handleStart)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/channels/{name}/stop",
		core.WithAPIPermission("playout:control", http.HandlerFunc(m.handleStop)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/channels/{name}/switch",
		core.WithAPIPermission("playout:control", http.HandlerFunc(m.handleSwitch)))
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, m.Status())
}

type apiError struct {
	status  int
	message string
}

type epgQuery struct {
	from    time.Time
	to      time.Time
	runners []*channelRunner
}

func (m *Module) parseEPGQuery(r *http.Request) (epgQuery, *apiError) {
	cfg := m.cfg.Load()
	if cfg == nil {
		return epgQuery{}, &apiError{http.StatusServiceUnavailable, "playout is not configured"}
	}
	maxHours := int(m.epgWindow(cfg) / time.Hour)
	if maxHours < 1 {
		maxHours = 1
	}
	hours := maxHours
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxHours {
			return epgQuery{}, &apiError{http.StatusBadRequest,
				fmt.Sprintf("hours must be an integer between 1 and %d", maxHours)}
		}
		hours = parsed
	}
	var selected []*channelRunner
	if name := strings.TrimSpace(r.URL.Query().Get("channel")); name != "" {
		runner, ok := m.byName[name]
		if !ok {
			return epgQuery{}, &apiError{http.StatusNotFound, "channel not found"}
		}
		if runner.disabled {
			return epgQuery{}, &apiError{http.StatusNotFound, "channel is disabled"}
		}
		selected = []*channelRunner{runner}
	} else {
		for _, runner := range m.runners {
			if !runner.disabled {
				selected = append(selected, runner)
			}
		}
	}
	from := m.now().UTC()
	return epgQuery{from: from, to: from.Add(time.Duration(hours) * time.Hour), runners: selected}, nil
}

func (m *Module) epgPrograms(q epgQuery) ([]Program, bool) {
	programs := make([]Program, 0)
	if len(q.runners) == 0 {
		return programs, false
	}
	// Share the response budget across the selected channels so a large
	// multi-channel query stays bounded.
	perChannel := maxEPGPrograms/len(q.runners) + 1
	truncated := false
	for _, runner := range q.runners {
		snap := runner.snap.Load()
		sched := newSchedule(runner.cfg, snap.anchor)
		list, cut := sched.programs(runner.cfg.Name, runner.streamKey, q.from, q.to, perChannel)
		programs = append(programs, list...)
		if cut {
			truncated = true
		}
	}
	sort.SliceStable(programs, func(i, j int) bool {
		if !programs[i].Start.Equal(programs[j].Start) {
			return programs[i].Start.Before(programs[j].Start)
		}
		if programs[i].Channel != programs[j].Channel {
			return programs[i].Channel < programs[j].Channel
		}
		return programs[i].ItemIndex < programs[j].ItemIndex
	})
	if len(programs) > maxEPGPrograms {
		programs = programs[:maxEPGPrograms]
		truncated = true
	}
	return programs, truncated
}

func (m *Module) handleEPG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, apiErr := m.parseEPGQuery(r)
	if apiErr != nil {
		writeJSON(w, apiErr.status, map[string]string{"error": apiErr.message})
		return
	}
	programs, truncated := m.epgPrograms(q)
	writeJSON(w, http.StatusOK, EPGResponse{From: q.from, To: q.to, Truncated: truncated, Programs: programs})
}

const xmltvTimeLayout = "20060102150405 -0700"

type xmltvDocument struct {
	XMLName    xml.Name         `xml:"tv"`
	Generator  string           `xml:"generator-info-name,attr"`
	Channels   []xmltvChannel   `xml:"channel"`
	Programmes []xmltvProgramme `xml:"programme"`
}

type xmltvChannel struct {
	ID          string `xml:"id,attr"`
	DisplayName string `xml:"display-name"`
}

type xmltvProgramme struct {
	Start   string `xml:"start,attr"`
	Stop    string `xml:"stop,attr"`
	Channel string `xml:"channel,attr"`
	Title   string `xml:"title"`
	Desc    string `xml:"desc,omitempty"`
}

// handleEPGXML renders the same EPG window as XMLTV so IPTV players and
// guides can consume the schedule.
func (m *Module) handleEPGXML(w http.ResponseWriter, r *http.Request) {
	q, apiErr := m.parseEPGQuery(r)
	if apiErr != nil {
		writeJSON(w, apiErr.status, map[string]string{"error": apiErr.message})
		return
	}
	programs, _ := m.epgPrograms(q)
	doc := xmltvDocument{Generator: "LiveForge"}
	for _, runner := range q.runners {
		doc.Channels = append(doc.Channels, xmltvChannel{ID: runner.streamKey, DisplayName: runner.cfg.Name})
	}
	for _, p := range programs {
		doc.Programmes = append(doc.Programmes, xmltvProgramme{
			Start:   p.Start.UTC().Format(xmltvTimeLayout),
			Stop:    p.End.UTC().Format(xmltvTimeLayout),
			Channel: p.StreamKey,
			Title:   p.Title,
			Desc:    p.Description,
		})
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, xml.Header)
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	_ = enc.Encode(doc)
}

func (m *Module) handleStart(w http.ResponseWriter, r *http.Request) {
	m.handleControl(w, r, controlRequest{action: actionStart})
}

func (m *Module) handleStop(w http.ResponseWriter, r *http.Request) {
	m.handleControl(w, r, controlRequest{action: actionStop})
}

func (m *Module) handleSwitch(w http.ResponseWriter, r *http.Request) {
	req, apiErr := parseSwitchRequest(w, r)
	if apiErr != nil {
		writeJSON(w, apiErr.status, map[string]string{"error": apiErr.message})
		return
	}
	m.handleControl(w, r, req)
}

type switchBody struct {
	Index *int  `json:"index"`
	Next  *bool `json:"next"`
}

func parseSwitchRequest(w http.ResponseWriter, r *http.Request) (controlRequest, *apiError) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxControlBodyBytes))
	dec.DisallowUnknownFields()
	var body switchBody
	if err := dec.Decode(&body); err != nil {
		return controlRequest{}, &apiError{http.StatusBadRequest, "invalid request body: " + err.Error()}
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return controlRequest{}, &apiError{http.StatusBadRequest, "invalid request body: unexpected trailing data"}
	}
	wantsNext := body.Next != nil && *body.Next
	switch {
	case body.Index == nil && !wantsNext:
		return controlRequest{}, &apiError{http.StatusBadRequest, "specify either index or next"}
	case body.Index != nil && wantsNext:
		return controlRequest{}, &apiError{http.StatusBadRequest, "specify either index or next, not both"}
	case wantsNext:
		return controlRequest{action: actionSwitch, next: true}, nil
	case *body.Index < 0:
		return controlRequest{}, &apiError{http.StatusBadRequest, "index must not be negative"}
	}
	return controlRequest{action: actionSwitch, index: *body.Index}, nil
}

func (m *Module) handleControl(w http.ResponseWriter, r *http.Request, req controlRequest) {
	runner, ok := m.byName[r.PathValue("name")]
	cfg := m.cfg.Load()
	if !ok || cfg == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "channel not found"})
		return
	}
	if !cfg.Enabled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "playout is disabled"})
		return
	}
	if runner.disabled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "channel is disabled"})
		return
	}
	if req.action == actionSwitch && !req.next && (req.index < 0 || req.index >= len(runner.cfg.Items)) {
		writeJSON(w, http.StatusBadRequest,
			map[string]string{"error": fmt.Sprintf("index must be between 0 and %d", len(runner.cfg.Items)-1)})
		return
	}
	req.done = make(chan struct{})
	select {
	case runner.reqs <- req:
	case <-m.stopCh:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "playout module is closed"})
		return
	case <-r.Context().Done():
		return
	}
	select {
	case <-req.done:
	case <-r.Context().Done():
		return
	}
	writeJSON(w, http.StatusOK, runner.status())
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
