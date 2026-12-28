package gb28181

import (
	"bytes"
	"encoding/xml"
)

// XMLMessage is the root element for GB28181 XML messages.
type XMLMessage struct {
	XMLName  xml.Name `xml:""`
	CmdType  string   `xml:"CmdType"`
	SN       int      `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
}

// KeepaliveMessage represents a Keepalive notification from a device.
type KeepaliveMessage struct {
	XMLName  xml.Name `xml:"Notify"`
	CmdType  string   `xml:"CmdType"`
	SN       int      `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
	Status   string   `xml:"Status"`
}

// CatalogQuery represents a catalog query sent to a device.
type CatalogQuery struct {
	XMLName  xml.Name `xml:"Query"`
	CmdType  string   `xml:"CmdType"`
	SN       int      `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
}

// CatalogResponse represents a catalog response from a device.
type CatalogResponse struct {
	XMLName    xml.Name          `xml:"Response"`
	CmdType    string            `xml:"CmdType"`
	SN         int               `xml:"SN"`
	DeviceID   string            `xml:"DeviceID"`
	SumNum     int               `xml:"SumNum"`
	DeviceList CatalogDeviceList `xml:"DeviceList"`
}

// CatalogDeviceList wraps the list of items in a catalog response.
type CatalogDeviceList struct {
	Num   int           `xml:"Num,attr"`
	Items []CatalogItem `xml:"Item"`
}

// CatalogItem represents a single channel/device in a catalog response.
type CatalogItem struct {
	DeviceID     string  `xml:"DeviceID"`
	Name         string  `xml:"Name"`
	Manufacturer string  `xml:"Manufacturer"`
	Status       string  `xml:"Status"`
	PTZType      int     `xml:"PTZType"`
	Longitude    float64 `xml:"Longitude"`
	Latitude     float64 `xml:"Latitude"`
}

// DeviceInfoResponse represents a DeviceInfo response.
type DeviceInfoResponse struct {
	XMLName      xml.Name `xml:"Response"`
	CmdType      string   `xml:"CmdType"`
	SN           int      `xml:"SN"`
	DeviceID     string   `xml:"DeviceID"`
	DeviceName   string   `xml:"DeviceName"`
	Manufacturer string   `xml:"Manufacturer"`
	Model        string   `xml:"Model"`
	Firmware     string   `xml:"Firmware"`
}

// AlarmNotify represents an alarm notification from a device.
type AlarmNotify struct {
	XMLName       xml.Name `xml:"Notify"`
	CmdType       string   `xml:"CmdType"`
	SN            int      `xml:"SN"`
	DeviceID      string   `xml:"DeviceID"`
	AlarmPriority string   `xml:"AlarmPriority"`
	AlarmMethod   string   `xml:"AlarmMethod"`
	AlarmType     string   `xml:"AlarmType"`
	AlarmTime     string   `xml:"AlarmTime"`
}

// PTZControlMessage represents a PTZ control command sent to a device.
type PTZControlMessage struct {
	XMLName  xml.Name `xml:"Control"`
	CmdType  string   `xml:"CmdType"`
	SN       int      `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
	PTZCmd   string   `xml:"PTZCmd"`
}

// BuildCatalogQuery creates a catalog query XML body.
func BuildCatalogQuery(sn int, deviceID string) []byte {
	q := CatalogQuery{
		CmdType:  "Catalog",
		SN:       sn,
		DeviceID: deviceID,
	}
	data, _ := xml.MarshalIndent(q, "", "  ")
	return append([]byte(xml.Header), data...)
}

// BuildPTZControl creates a PTZ control XML body.
func BuildPTZControl(sn int, channelID, ptzCmd string) []byte {
	msg := PTZControlMessage{
		CmdType:  "DeviceControl",
		SN:       sn,
		DeviceID: channelID,
		PTZCmd:   ptzCmd,
	}
	data, _ := xml.MarshalIndent(msg, "", "  ")
	return append([]byte(xml.Header), data...)
}

// ParseMessageType detects the CmdType from an XML body.
func ParseMessageType(data []byte) string {
	var msg XMLMessage
	if err := xml.Unmarshal(data, &msg); err != nil {
		return ""
	}
	return msg.CmdType
}

// ParseKeepalive parses a keepalive message.
func ParseKeepalive(data []byte) (*KeepaliveMessage, error) {
	var msg KeepaliveMessage
	if err := xml.Unmarshal(data, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// ParseCatalogResponse parses a catalog response.
func ParseCatalogResponse(data []byte) (*CatalogResponse, error) {
	var resp CatalogResponse
	if err := xml.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ParseAlarmNotify parses an alarm notification.
func ParseAlarmNotify(data []byte) (*AlarmNotify, error) {
	var notify AlarmNotify
	if err := xml.Unmarshal(data, &notify); err != nil {
		return nil, err
	}
	return &notify, nil
}

// BroadcastNotify is the Broadcast MESSAGE body that asks a device to start
// receiving platform voice audio. The device answers with an audio INVITE.
type BroadcastNotify struct {
	XMLName  xml.Name `xml:"Notify"`
	CmdType  string   `xml:"CmdType"`
	SN       int      `xml:"SN"`
	SourceID string   `xml:"SourceID"`
	TargetID string   `xml:"TargetID"`
}

// KeepaliveNotify is the Keepalive MESSAGE body sent by a device or a lower
// cascaded platform.
type KeepaliveNotify struct {
	XMLName  xml.Name `xml:"Notify"`
	CmdType  string   `xml:"CmdType"`
	SN       int      `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
	Status   string   `xml:"Status"`
}

// DeviceControlMessage represents a DeviceControl command such as PTZ.
type DeviceControlMessage struct {
	XMLName  xml.Name `xml:"Control"`
	CmdType  string   `xml:"CmdType"`
	SN       int      `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
	PTZCmd   string   `xml:"PTZCmd"`
}

// BuildBroadcastNotify creates a Broadcast Notify XML body.
func BuildBroadcastNotify(sn int, sourceID, targetID string) []byte {
	msg := BroadcastNotify{
		CmdType:  "Broadcast",
		SN:       sn,
		SourceID: sourceID,
		TargetID: targetID,
	}
	data, _ := xml.MarshalIndent(msg, "", "  ")
	return append([]byte(xml.Header), data...)
}

// BuildKeepaliveNotify creates a Keepalive Notify XML body.
func BuildKeepaliveNotify(sn int, deviceID string) []byte {
	msg := KeepaliveNotify{
		CmdType:  "Keepalive",
		SN:       sn,
		DeviceID: deviceID,
		Status:   "OK",
	}
	data, _ := xml.MarshalIndent(msg, "", "  ")
	return append([]byte(xml.Header), data...)
}

// BuildCatalogResponse creates a Catalog Response XML body listing channels.
func BuildCatalogResponse(sn int, deviceID string, channels []*Channel) []byte {
	items := make([]CatalogItem, 0, len(channels))
	for _, ch := range channels {
		if ch == nil {
			continue
		}
		status := ch.Status
		if status == "" {
			status = "ON"
		}
		items = append(items, CatalogItem{
			DeviceID:     ch.ChannelID,
			Name:         ch.Name,
			Manufacturer: ch.Manufacturer,
			Status:       status,
			PTZType:      ch.PTZType,
			Longitude:    ch.Longitude,
			Latitude:     ch.Latitude,
		})
	}
	resp := CatalogResponse{
		CmdType:    "Catalog",
		SN:         sn,
		DeviceID:   deviceID,
		SumNum:     len(items),
		DeviceList: CatalogDeviceList{Num: len(items), Items: items},
	}
	data, _ := xml.MarshalIndent(resp, "", "  ")
	return append([]byte(xml.Header), data...)
}

// ParseCatalogQuery parses a Catalog Query message.
func ParseCatalogQuery(data []byte) (*CatalogQuery, error) {
	var query CatalogQuery
	if err := xml.Unmarshal(data, &query); err != nil {
		return nil, err
	}
	return &query, nil
}

// BuildDeviceInfoResponse creates a DeviceInfo Response XML body.
func BuildDeviceInfoResponse(sn int, deviceID, deviceName string) []byte {
	resp := DeviceInfoResponse{
		CmdType:      "DeviceInfo",
		SN:           sn,
		DeviceID:     deviceID,
		DeviceName:   deviceName,
		Manufacturer: "LiveForge",
		Model:        "LiveForge GB28181",
		Firmware:     "liveforge",
	}
	data, _ := xml.MarshalIndent(resp, "", "  ")
	return append([]byte(xml.Header), data...)
}

// ParseDeviceControl parses a DeviceControl message.
func ParseDeviceControl(data []byte) (*DeviceControlMessage, error) {
	var msg DeviceControlMessage
	if err := xml.Unmarshal(data, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// XMLRootElement returns the local name of the first XML element in data.
func XMLRootElement(data []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.Token()
		if err != nil {
			return ""
		}
		if start, ok := token.(xml.StartElement); ok {
			return start.Name.Local
		}
	}
}
