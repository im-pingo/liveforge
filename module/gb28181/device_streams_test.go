package gb28181

import (
	"testing"
	"time"
)

func TestStreamKeysForDevice(t *testing.T) {
	m := &Module{registry: NewDeviceRegistry(time.Minute, "")}
	m.registry.Register("34020000001320000001", "127.0.0.1:5060", "udp")
	m.registry.UpdateChannels("34020000001320000001", map[string]*Channel{
		"34020000001310000002": {ChannelID: "34020000001310000002"},
		"34020000001310000001": {ChannelID: "34020000001310000001"},
	})
	m.handler = &handler{prefix: "gb28181"}

	keys := m.StreamKeysForDevice("34020000001320000001")
	if len(keys) != 2 || keys[0] != "gb28181/34020000001310000001" || keys[1] != "gb28181/34020000001310000002" {
		t.Fatalf("keys = %+v", keys)
	}
	if keys := m.StreamKeysForDevice("unknown"); len(keys) != 0 {
		t.Fatalf("unknown device keys = %+v", keys)
	}
	if keys := m.StreamKeysForDevice("  "); len(keys) != 0 {
		t.Fatalf("blank device keys = %+v", keys)
	}
}
