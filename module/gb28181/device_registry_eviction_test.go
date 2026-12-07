package gb28181

import (
	"testing"
	"time"
)

func TestDeviceRegistryEvictsLongOfflineDevices(t *testing.T) {
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	registry.Register("dev-offline", "127.0.0.1:5060", "udp")

	registry.mu.Lock()
	registry.devices["dev-offline"].Status = DeviceStatusOffline
	registry.offlineSince["dev-offline"] = time.Now().Add(-time.Hour)
	registry.mu.Unlock()

	registry.checkKeepalives(nil)
	if device := registry.Get("dev-offline"); device != nil {
		t.Fatalf("offline device was retained: %+v", device)
	}
}

func TestDeviceRegistryBoundsDeviceCount(t *testing.T) {
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	registry.SetMaxDevices(2)
	registry.Register("dev-a", "127.0.0.1:5060", "udp")
	registry.Register("dev-b", "127.0.0.1:5061", "udp")

	registry.mu.Lock()
	registry.devices["dev-a"].LastKeepalive = time.Now().Add(-time.Hour)
	registry.mu.Unlock()

	registry.Register("dev-c", "127.0.0.1:5062", "udp")
	if device := registry.Get("dev-a"); device != nil {
		t.Fatal("least recently seen device was not evicted at capacity")
	}
	if registry.Get("dev-b") == nil || registry.Get("dev-c") == nil {
		t.Fatalf("active devices were evicted: %+v", registry.All())
	}
}
