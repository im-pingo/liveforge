package gb28181

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestGBManagementReadRoutesReturnRegistryAndSessionState(t *testing.T) {
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	registry.Register("device-1", "127.0.0.1:5060", "udp")
	registry.UpdateChannels("device-1", map[string]*Channel{
		"channel-1": {ChannelID: "channel-1", Name: "Front gate", Manufacturer: "CameraCo", Status: "ON", PTZType: 1},
	})
	sessions := NewSessionManager()
	sessions.Add(&MediaSession{ID: "call-1", DeviceID: "device-1", ChannelID: "channel-1", StreamKey: "gb28181/channel-1", Direction: SessionDirectionOutbound, State: SessionStateStreaming, LocalPort: 43000, Transport: "udp"})
	server := core.NewServer(config.Defaults())
	registerAPI(server, &Module{registry: registry, sessions: sessions})

	devices := gbReadResponse[[]struct {
		DeviceID     string `json:"device_id"`
		Status       string `json:"status"`
		ChannelCount int    `json:"channel_count"`
	}](t, server, "GET "+apiPrefix+"/devices", apiPrefix+"/devices")
	if len(devices) != 1 || devices[0].DeviceID != "device-1" || devices[0].Status != "online" || devices[0].ChannelCount != 1 {
		t.Fatalf("device list = %+v", devices)
	}

	detail := gbReadResponse[struct {
		DeviceID string `json:"device_id"`
		Channels []struct {
			ChannelID string `json:"channel_id"`
			Name      string `json:"name"`
			PTZType   int    `json:"ptz_type"`
		} `json:"channels"`
	}](t, server, "GET "+apiPrefix+"/devices/", apiPrefix+"/devices/device-1")
	if detail.DeviceID != "device-1" || len(detail.Channels) != 1 || detail.Channels[0].ChannelID != "channel-1" || detail.Channels[0].Name != "Front gate" || detail.Channels[0].PTZType != 1 {
		t.Fatalf("device detail = %+v", detail)
	}

	for _, path := range []string{apiPrefix + "/channels", apiPrefix + "/channels?device_id=device-1"} {
		channels := gbReadResponse[[]struct {
			ChannelID    string `json:"channel_id"`
			Manufacturer string `json:"manufacturer"`
		}](t, server, "GET "+apiPrefix+"/channels", path)
		if len(channels) != 1 || channels[0].ChannelID != "channel-1" || channels[0].Manufacturer != "CameraCo" {
			t.Fatalf("channel list for %q = %+v", path, channels)
		}
	}

	listed := gbReadResponse[[]struct {
		ID        string `json:"id"`
		Direction string `json:"direction"`
		State     string `json:"state"`
		LocalPort int    `json:"local_port"`
	}](t, server, "GET "+apiPrefix+"/sessions", apiPrefix+"/sessions")
	if len(listed) != 1 || listed[0].ID != "call-1" || listed[0].Direction != "outbound" || listed[0].State != "streaming" || listed[0].LocalPort != 43000 {
		t.Fatalf("session list = %+v", listed)
	}
}

func TestGBManagementReadRoutesRejectUnknownEntities(t *testing.T) {
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	server := core.NewServer(config.Defaults())
	registerAPI(server, &Module{registry: registry, sessions: NewSessionManager()})
	cases := []struct {
		pattern, path string
		status        int
	}{
		{"GET " + apiPrefix + "/devices/", apiPrefix + "/devices/", http.StatusBadRequest},
		{"GET " + apiPrefix + "/devices/", apiPrefix + "/devices/missing", http.StatusNotFound},
		{"GET " + apiPrefix + "/channels", apiPrefix + "/channels?device_id=missing", http.StatusNotFound},
	}
	for _, test := range cases {
		recorder := gbRequest(t, server, test.pattern, test.path)
		if recorder.Code != test.status || recorder.Header().Get("Content-Type") != "application/json" {
			t.Errorf("GET %s status=%d content-type=%q, want %d", test.path, recorder.Code, recorder.Header().Get("Content-Type"), test.status)
		}
	}
}

func gbReadResponse[T any](t *testing.T, server *core.Server, pattern, path string) T {
	t.Helper()
	recorder := gbRequest(t, server, pattern, path)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%q", path, recorder.Code, recorder.Body.String())
	}
	var value T
	if err := json.Unmarshal(recorder.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func gbRequest(t *testing.T, server *core.Server, pattern, path string) *httptest.ResponseRecorder {
	t.Helper()
	handler := server.APIHandlers()[pattern]
	if handler == nil {
		t.Fatalf("missing route %q", pattern)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder
}
