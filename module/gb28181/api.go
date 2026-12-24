package gb28181

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/core"
	sipmod "github.com/im-pingo/liveforge/module/sip"
)

const apiPrefix = "/api/v1/gb28181"

// registerAPI registers GB28181 HTTP API endpoints on the server.
func registerAPI(s *core.Server, m *Module) {
	// Devices
	s.RegisterAPIHandler("GET "+apiPrefix+"/devices", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiListDevices)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/devices/", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiDeviceDetail)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/devices/", core.WithAPIPermission("gb28181:delete", http.HandlerFunc(m.apiDeleteDevice)))

	// Channels
	s.RegisterAPIHandler("GET "+apiPrefix+"/channels", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiListChannels)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/channels/", core.WithAPIPermission("gb28181:control", http.HandlerFunc(m.apiChannelAction)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/channels/", core.WithAPIPermission("gb28181:manage", http.HandlerFunc(m.apiChannelAction)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/channels/{channel_id}/play", core.WithAPIPermission("gb28181:control", http.HandlerFunc(m.apiChannelAction)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/channels/{channel_id}/playback", core.WithAPIPermission("gb28181:control", http.HandlerFunc(m.apiChannelAction)))

	// Sessions
	s.RegisterAPIHandler("GET "+apiPrefix+"/sessions", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiListSessions)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/sessions/", core.WithAPIPermission("gb28181:delete", http.HandlerFunc(m.apiDeleteSession)))

	// Voice broadcast
	s.RegisterAPIHandler("GET "+apiPrefix+"/broadcasts", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiListBroadcasts)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/channels/{channel_id}/broadcast", core.WithAPIPermission("gb28181:control", http.HandlerFunc(m.apiChannelAction)))

	// Cascade status
	s.RegisterAPIHandler("GET "+apiPrefix+"/cascade", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiCascadeStatus)))

	// Alarms
	s.RegisterAPIHandler("GET "+apiPrefix+"/alarms", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiListAlarms)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/test", core.WithAPIPermission("gb28181:read", http.HandlerFunc(m.apiSelfTest)))
}

func (m *Module) apiSelfTest(w http.ResponseWriter, r *http.Request) {
	report, err := m.RunSelfTest(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// extractPathParam extracts the remaining path after the given prefix.
func extractPathParam(path, prefix string) string {
	return strings.TrimPrefix(path, prefix)
}

// --- Device endpoints ---

func (m *Module) apiListDevices(w http.ResponseWriter, r *http.Request) {
	devices := m.registry.All()
	type deviceDTO struct {
		DeviceID      string    `json:"device_id"`
		RemoteAddr    string    `json:"remote_addr"`
		Transport     string    `json:"transport"`
		Status        string    `json:"status"`
		RegisteredAt  time.Time `json:"registered_at"`
		LastKeepalive time.Time `json:"last_keepalive"`
		ChannelCount  int       `json:"channel_count"`
	}
	out := make([]deviceDTO, 0, len(devices))
	for _, d := range devices {
		out = append(out, deviceDTO{
			DeviceID:      d.DeviceID,
			RemoteAddr:    d.RemoteAddr,
			Transport:     d.Transport,
			Status:        d.Status.String(),
			RegisteredAt:  d.RegisteredAt,
			LastKeepalive: d.LastKeepalive,
			ChannelCount:  len(d.Channels),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (m *Module) apiDeviceDetail(w http.ResponseWriter, r *http.Request) {
	deviceID := extractPathParam(r.URL.Path, apiPrefix+"/devices/")
	if deviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing device_id"})
		return
	}

	dev := m.registry.Get(deviceID)
	if dev == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
		return
	}

	type channelDTO struct {
		ChannelID    string  `json:"channel_id"`
		Name         string  `json:"name"`
		Manufacturer string  `json:"manufacturer"`
		Status       string  `json:"status"`
		PTZType      int     `json:"ptz_type"`
		Latitude     float64 `json:"latitude"`
		Longitude    float64 `json:"longitude"`
	}
	channels := make([]channelDTO, 0, len(dev.Channels))
	for _, ch := range dev.Channels {
		channels = append(channels, channelDTO{
			ChannelID:    ch.ChannelID,
			Name:         ch.Name,
			Manufacturer: ch.Manufacturer,
			Status:       ch.Status,
			PTZType:      ch.PTZType,
			Latitude:     ch.Latitude,
			Longitude:    ch.Longitude,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"device_id":      dev.DeviceID,
		"remote_addr":    dev.RemoteAddr,
		"transport":      dev.Transport,
		"status":         dev.Status.String(),
		"registered_at":  dev.RegisteredAt,
		"last_keepalive": dev.LastKeepalive,
		"channel_count":  len(dev.Channels),
		"channels":       channels,
	})
}

func (m *Module) apiDeleteDevice(w http.ResponseWriter, r *http.Request) {
	deviceID := extractPathParam(r.URL.Path, apiPrefix+"/devices/")
	if deviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing device_id"})
		return
	}

	if m.registry.Get(deviceID) == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
		return
	}

	m.handler.closeSessionsByDevice(deviceID)
	m.registry.Unregister(deviceID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "unregistered"})
}

// --- Channel endpoints ---

func (m *Module) apiListChannels(w http.ResponseWriter, r *http.Request) {
	deviceID := r.URL.Query().Get("device_id")
	type channelDTO struct {
		ChannelID    string  `json:"channel_id"`
		Name         string  `json:"name"`
		Manufacturer string  `json:"manufacturer"`
		Status       string  `json:"status"`
		PTZType      int     `json:"ptz_type"`
		Latitude     float64 `json:"latitude"`
		Longitude    float64 `json:"longitude"`
	}

	var channels []*Channel
	if deviceID != "" {
		dev := m.registry.Get(deviceID)
		if dev == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
			return
		}
		for _, ch := range dev.Channels {
			channels = append(channels, ch)
		}
	} else {
		channels = m.registry.AllChannels()
	}

	out := make([]channelDTO, 0, len(channels))
	for _, ch := range channels {
		out = append(out, channelDTO{
			ChannelID:    ch.ChannelID,
			Name:         ch.Name,
			Manufacturer: ch.Manufacturer,
			Status:       ch.Status,
			PTZType:      ch.PTZType,
			Latitude:     ch.Latitude,
			Longitude:    ch.Longitude,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// apiChannelAction handles POST/DELETE on /channels/{channelID}/{action}
// Routes:
//
//	POST   /channels/{channelID}/play      - start live view
//	DELETE /channels/{channelID}/play      - stop live view
//	POST   /channels/{channelID}/playback  - start playback
//	DELETE /channels/{channelID}/playback  - stop playback
//	POST   /channels/{channelID}/ptz       - PTZ control
//	POST   /channels/{channelID}/catalog   - catalog query
//	POST   /channels/{channelID}/broadcast - start voice broadcast (text or audio)
//	DELETE /channels/{channelID}/broadcast - stop voice broadcast
func (m *Module) apiChannelAction(w http.ResponseWriter, r *http.Request) {
	rest := extractPathParam(r.URL.Path, apiPrefix+"/channels/")
	// rest = "{channelID}/{action}"
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid path, expected /channels/{channelID}/{action}"})
		return
	}
	channelID := parts[0]
	action := parts[1]

	switch {
	case action == "play" && r.Method == http.MethodPost:
		m.apiPlay(w, r, channelID)
	case action == "play" && r.Method == http.MethodDelete:
		m.apiStopPlay(w, r, channelID)
	case action == "playback" && r.Method == http.MethodPost:
		m.apiPlayback(w, r, channelID)
	case action == "playback" && r.Method == http.MethodDelete:
		m.apiStopPlayback(w, r, channelID)
	case action == "ptz" && r.Method == http.MethodPost:
		m.apiPTZ(w, r, channelID)
	case action == "catalog" && r.Method == http.MethodPost:
		m.apiCatalog(w, r, channelID)
	case action == "broadcast" && r.Method == http.MethodPost:
		m.apiBroadcast(w, r, channelID)
	case action == "broadcast" && r.Method == http.MethodDelete:
		m.apiStopBroadcast(w, r, channelID)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": fmt.Sprintf("unknown action: %s %s", r.Method, action)})
	}
}

func (m *Module) apiPlay(w http.ResponseWriter, r *http.Request, channelID string) {
	device, _ := m.registry.FindChannel(channelID)
	if device == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "channel not found"})
		return
	}

	session, err := m.invite.invite(r.Context(), device, channelID, httpEventParams(r))
	if err != nil {
		if errors.Is(err, errPublishUnauthorized) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	snapshot := session.Snapshot()
	writeJSON(w, http.StatusOK, map[string]string{
		"stream_key": snapshot.StreamKey,
		"session_id": snapshot.ID,
	})
}

func (m *Module) apiStopPlay(w http.ResponseWriter, r *http.Request, channelID string) {
	sessions := m.sessions.GetByChannel(channelID)
	if len(sessions) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no active session for channel"})
		return
	}

	m.handler.closeSessionsByChannel(channelID)

	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

func (m *Module) apiPlayback(w http.ResponseWriter, r *http.Request, channelID string) {
	var req struct {
		StartTime string `json:"start_time"`
		EndTime   string `json:"end_time"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.StartTime == "" || req.EndTime == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "start_time, end_time required"})
		return
	}

	startTime, err := time.Parse(time.RFC3339, req.StartTime)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid start_time format (use RFC3339)"})
		return
	}
	endTime, err := time.Parse(time.RFC3339, req.EndTime)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid end_time format (use RFC3339)"})
		return
	}

	device, _ := m.registry.FindChannel(channelID)
	if device == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "channel not found"})
		return
	}

	session, err := m.playback.playback(r.Context(), device, channelID, startTime, endTime, httpEventParams(r))
	if err != nil {
		if errors.Is(err, errPublishUnauthorized) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	snapshot := session.Snapshot()
	writeJSON(w, http.StatusOK, map[string]string{
		"stream_key": snapshot.StreamKey,
		"session_id": snapshot.ID,
	})
}

func (m *Module) apiStopPlayback(w http.ResponseWriter, r *http.Request, channelID string) {
	// Same logic as stop play — close sessions for this channel
	m.apiStopPlay(w, r, channelID)
}

func (m *Module) apiPTZ(w http.ResponseWriter, r *http.Request, channelID string) {
	var req struct {
		Command string `json:"command"`
		HSpeed  uint8  `json:"h_speed"`
		VSpeed  uint8  `json:"v_speed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Command == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "command required"})
		return
	}

	device, _ := m.registry.FindChannel(channelID)
	if device == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "channel not found"})
		return
	}

	var ptzCmd string
	switch strings.ToLower(req.Command) {
	case "up":
		ptzCmd = BuildPTZCmd(PTZUp, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "down":
		ptzCmd = BuildPTZCmd(PTZDown, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "left":
		ptzCmd = BuildPTZCmd(PTZLeft, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "right":
		ptzCmd = BuildPTZCmd(PTZRight, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "upleft":
		ptzCmd = BuildPTZCmd(PTZUpLeft, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "upright":
		ptzCmd = BuildPTZCmd(PTZUpRight, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "downleft":
		ptzCmd = BuildPTZCmd(PTZDownLeft, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "downright":
		ptzCmd = BuildPTZCmd(PTZDownRight, PTZZoomStop, req.HSpeed, req.VSpeed)
	case "zoomin":
		ptzCmd = BuildPTZCmd(PTZStop, PTZZoomIn, 0, 0)
	case "zoomout":
		ptzCmd = BuildPTZCmd(PTZStop, PTZZoomOut, 0, 0)
	case "stop":
		ptzCmd = BuildPTZStopCmd()
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("unknown command: %s", req.Command)})
		return
	}

	body := BuildPTZControl(1, channelID, ptzCmd)
	if err := sendSIPMessage(r.Context(), m.sipService, device, channelID, body); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (m *Module) apiCatalog(w http.ResponseWriter, r *http.Request, channelID string) {
	// channelID here is actually used as deviceID for catalog query context
	// but we look up the parent device from the channel
	device, _ := m.registry.FindChannel(channelID)
	if device == nil {
		// Try as device ID directly
		device = m.registry.Get(channelID)
	}
	if device == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
		return
	}

	if err := m.catalog.query(r.Context(), device); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "query sent"})
}

// --- Voice broadcast endpoints ---

const (
	// maxBroadcastJSONBytes bounds the JSON text request body.
	maxBroadcastJSONBytes = 64 << 10
	// maxBroadcastUploadBytes bounds raw audio uploads (WAV or PCM16).
	maxBroadcastUploadBytes = 16 << 20
)

// apiBroadcast starts a voice broadcast on a channel. A JSON body
// {"text": "..."} is synthesized through the configured TTS endpoint; any
// other content type is treated as raw audio (WAV or PCM16).
func (m *Module) apiBroadcast(w http.ResponseWriter, r *http.Request, channelID string) {
	if m.broadcast == nil || !m.broadcast.cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "gb28181 voice broadcast is disabled"})
		return
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	req := core.VoiceBroadcastRequest{ChannelID: channelID}
	if mediaType == "application/json" {
		var body struct {
			Text string `json:"text"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBroadcastJSONBytes)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		req.Text = body.Text
	} else {
		data, err := io.ReadAll(io.LimitReader(r.Body, maxBroadcastUploadBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read audio body"})
			return
		}
		if len(data) > maxBroadcastUploadBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "audio payload exceeds limit"})
			return
		}
		req.Audio = data
		req.ContentType = r.Header.Get("Content-Type")
	}

	result, err := m.broadcast.Broadcast(r.Context(), req)
	if err != nil {
		writeBroadcastError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (m *Module) apiStopBroadcast(w http.ResponseWriter, r *http.Request, channelID string) {
	if m.broadcast == nil || !m.broadcast.cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "gb28181 voice broadcast is disabled"})
		return
	}
	if !m.broadcast.Stop(channelID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no active broadcast for channel"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

func (m *Module) apiListBroadcasts(w http.ResponseWriter, r *http.Request) {
	if m.broadcast == nil {
		writeJSON(w, http.StatusOK, []VoiceBroadcastSnapshot{})
		return
	}
	writeJSON(w, http.StatusOK, m.broadcast.List())
}

func writeBroadcastError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrVoiceBroadcastDisabled):
		status = http.StatusServiceUnavailable
	case errors.Is(err, ErrVoiceBroadcastChannelNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrVoiceBroadcastInvalid), errors.Is(err, ErrVoiceBroadcastUnsupportedAudio):
		status = http.StatusBadRequest
	case errors.Is(err, ErrVoiceBroadcastTTSFailed):
		status = http.StatusBadGateway
	case errors.Is(err, ErrVoiceBroadcastRejected):
		status = http.StatusBadGateway
	case errors.Is(err, ErrVoiceBroadcastTimeout), errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	case errors.Is(err, ErrVoiceBroadcastCanceled), errors.Is(err, context.Canceled):
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// --- Cascade endpoint ---

func (m *Module) apiCascadeStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, m.CascadeStatus())
}

// --- Session endpoints ---

func (m *Module) apiListSessions(w http.ResponseWriter, r *http.Request) {
	sessions := m.sessions.All()
	type sessionDTO struct {
		ID        string `json:"id"`
		DeviceID  string `json:"device_id"`
		ChannelID string `json:"channel_id"`
		StreamKey string `json:"stream_key"`
		Direction string `json:"direction"`
		State     string `json:"state"`
		LocalPort int    `json:"local_port"`
		Transport string `json:"transport"`
	}
	out := make([]sessionDTO, 0, len(sessions))
	for _, s := range sessions {
		snapshot := s.Snapshot()
		dir := "inbound"
		if snapshot.Direction == SessionDirectionOutbound {
			dir = "outbound"
		}
		out = append(out, sessionDTO{
			ID:        snapshot.ID,
			DeviceID:  snapshot.DeviceID,
			ChannelID: snapshot.ChannelID,
			StreamKey: snapshot.StreamKey,
			Direction: dir,
			State:     snapshot.State.String(),
			LocalPort: snapshot.LocalPort,
			Transport: snapshot.Transport,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (m *Module) apiDeleteSession(w http.ResponseWriter, r *http.Request) {
	sessionID := extractPathParam(r.URL.Path, apiPrefix+"/sessions/")
	if sessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing session_id"})
		return
	}

	session := m.sessions.Get(sessionID)
	if session == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}

	m.handler.closeSession(session, false)

	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

// --- Alarm endpoints ---

const (
	alarmDefaultLimit = 100
	alarmMaxLimit     = alarmStoreCapacity
)

func (m *Module) apiListAlarms(w http.ResponseWriter, r *http.Request) {
	if m.alarm == nil || m.alarm.store == nil {
		writeJSON(w, http.StatusOK, []AlarmRecord{})
		return
	}
	limit := alarmDefaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		if parsed > alarmMaxLimit {
			parsed = alarmMaxLimit
		}
		limit = parsed
	}
	q := r.URL.Query()
	writeJSON(w, http.StatusOK, m.alarm.store.list(q.Get("device_id"), q.Get("method"), q.Get("type"), limit))
}

// --- Helpers ---

// sendSIPMessage sends a SIP MESSAGE with MANSCDP+xml body to a device.
func sendSIPMessage(ctx context.Context, sipSvc sipmod.SIPService, device *Device, targetID string, body []byte) error {
	remoteIP := extractIP(device.RemoteAddr)
	remotePort := parsePort(device.RemoteAddr)

	toURI := sip.Uri{
		User: targetID,
		Host: remoteIP,
		Port: remotePort,
	}

	req := sip.NewRequest(sip.MESSAGE, toURI)
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@%s>;tag=%s", sipSvc.ServerID(), sipSvc.Domain(), generateTag())))
	req.AppendHeader(sip.NewHeader("To", fmt.Sprintf("<sip:%s@%s>", targetID, remoteIP)))
	req.AppendHeader(sip.NewHeader("Content-Type", "Application/MANSCDP+xml"))
	req.SetBody(body)

	_, err := sipSvc.SendRequest(ctx, req)
	return err
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data) //nolint:errcheck
}
