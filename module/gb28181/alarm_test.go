package gb28181

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestAlarmStoreKeepsNewestWithinCapacity(t *testing.T) {
	store := newAlarmStore(3)
	for i := 1; i <= 5; i++ {
		store.add(AlarmRecord{DeviceID: "device-1", Type: strconv.Itoa(i)})
	}

	records := store.list("", "", "", 0)
	if len(records) != 3 {
		t.Fatalf("retained %d records, want 3", len(records))
	}
	for i, want := range []string{"5", "4", "3"} {
		if records[i].Type != want {
			t.Fatalf("record %d type = %q, want %q (newest first)", i, records[i].Type, want)
		}
	}
	if records[0].ID != "5" || records[0].ReceivedAt.IsZero() {
		t.Fatalf("newest record = %+v, want assigned ID and receive time", records[0])
	}
}

func TestAlarmStoreFiltersAndLimits(t *testing.T) {
	store := newAlarmStore(10)
	store.add(AlarmRecord{DeviceID: "a", Method: "5", Type: "1"})
	store.add(AlarmRecord{DeviceID: "b", Method: "5", Type: "1"})
	store.add(AlarmRecord{DeviceID: "a", Method: "6", Type: "2"})

	if got := store.list("a", "", "", 0); len(got) != 2 {
		t.Fatalf("device filter returned %d records, want 2", len(got))
	}
	if got := store.list("a", "6", "", 0); len(got) != 1 || got[0].Type != "2" {
		t.Fatalf("method filter returned %+v", got)
	}
	if got := store.list("", "", "1", 1); len(got) != 1 || got[0].DeviceID != "b" {
		t.Fatalf("type filter with limit returned %+v, want newest match b", got)
	}
	if got := store.list("missing", "", "", 0); len(got) != 0 {
		t.Fatalf("unknown device returned %+v", got)
	}
}

func TestHandleAlarmStoresAndEmitsEvent(t *testing.T) {
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	registry.Register("device-1", "127.0.0.1:5060", "udp")

	server := core.NewServer(config.Defaults())
	captured := make(chan *core.EventContext, 1)
	server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventAlarm,
		Mode:  core.HookAsync,
		Handler: func(ctx *core.EventContext) error {
			captured <- ctx
			return nil
		},
	})

	alarm := &alarmHandler{registry: registry, store: newAlarmStore(8), bus: server.GetEventBus()}
	alarm.handleAlarm(&AlarmNotify{
		DeviceID:      "device-1",
		AlarmPriority: "1",
		AlarmMethod:   "5",
		AlarmType:     "2",
		AlarmTime:     "2026-12-08T10:00:00",
	})

	records := alarm.store.list("device-1", "", "", 0)
	if len(records) != 1 {
		t.Fatalf("stored %d alarms, want 1", len(records))
	}
	record := records[0]
	if record.Priority != "1" || record.Method != "5" || record.Type != "2" || record.AlarmTime != "2026-12-08T10:00:00" {
		t.Fatalf("stored alarm = %+v", record)
	}

	select {
	case ctx := <-captured:
		if ctx.Protocol != "gb28181" || ctx.RemoteAddr != "127.0.0.1:5060" {
			t.Fatalf("event context = %+v", ctx)
		}
		if ctx.Extra["alarm_id"] != record.ID || ctx.Extra["device_id"] != "device-1" {
			t.Fatalf("event extra = %+v", ctx.Extra)
		}
		if ctx.Extra["priority"] != "1" || ctx.Extra["method"] != "5" || ctx.Extra["type"] != "2" {
			t.Fatalf("event extra fields = %+v", ctx.Extra)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no alarm event was emitted")
	}
}

func TestHandleAlarmIgnoresUnknownDevice(t *testing.T) {
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	alarm := &alarmHandler{registry: registry, store: newAlarmStore(8)}

	alarm.handleAlarm(&AlarmNotify{DeviceID: "missing", AlarmType: "2"})

	if records := alarm.store.list("", "", "", 0); len(records) != 0 {
		t.Fatalf("unknown device alarm was retained: %+v", records)
	}
}

func TestGBAlarmAPIListsRetainedHistory(t *testing.T) {
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	store := newAlarmStore(4)
	store.add(AlarmRecord{DeviceID: "device-1", Method: "5", Type: "2"})
	store.add(AlarmRecord{DeviceID: "device-2", Method: "6", Type: "3"})

	server := core.NewServer(config.Defaults())
	registerAPI(server, &Module{registry: registry, sessions: NewSessionManager(), alarm: &alarmHandler{store: store}})

	alarms := gbReadResponse[[]AlarmRecord](t, server, "GET "+apiPrefix+"/alarms", apiPrefix+"/alarms")
	if len(alarms) != 2 || alarms[0].DeviceID != "device-2" || alarms[0].ReceivedAt.IsZero() {
		t.Fatalf("alarm list = %+v", alarms)
	}

	filtered := gbReadResponse[[]AlarmRecord](t, server, "GET "+apiPrefix+"/alarms", apiPrefix+"/alarms?device_id=device-1")
	if len(filtered) != 1 || filtered[0].DeviceID != "device-1" {
		t.Fatalf("filtered alarm list = %+v", filtered)
	}

	recorder := gbRequest(t, server, "GET "+apiPrefix+"/alarms", apiPrefix+"/alarms?limit=0")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("limit=0 status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}
