package gb28181

import (
	"sort"
	"strings"

	"github.com/im-pingo/liveforge/core"
)

// StreamKeysForDevice implements core.AlarmStreamResolver. Every catalog
// channel of the device is a candidate stream key under the configured
// prefix; callers decide which candidate is live.
func (m *Module) StreamKeysForDevice(deviceID string) []string {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" || m.registry == nil || m.handler == nil {
		return nil
	}
	device := m.registry.Get(deviceID)
	if device == nil || len(device.Channels) == 0 {
		return nil
	}
	keys := make([]string, 0, len(device.Channels))
	for channelID := range device.Channels {
		channelID = strings.TrimSpace(channelID)
		if channelID == "" {
			continue
		}
		keys = append(keys, m.handler.prefix+"/"+channelID)
	}
	sort.Strings(keys)
	return keys
}

var _ core.AlarmStreamResolver = (*Module)(nil)
