package core

// AlarmStreamResolver maps a GB28181 device to the stream keys it publishes.
// It lets an enrichment consumer resolve an alarm to a media stream without
// importing the GB28181 module.
type AlarmStreamResolver interface {
	StreamKeysForDevice(deviceID string) []string
}
