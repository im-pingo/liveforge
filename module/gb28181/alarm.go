package gb28181

import (
	"log/slog"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/core"
)

// alarmHandler processes incoming alarm notifications.
type alarmHandler struct {
	registry *DeviceRegistry
	store    *alarmStore
	bus      *core.EventBus
}

// handleAlarm processes an alarm notification from a device MESSAGE.
func (a *alarmHandler) handleAlarm(alarm *AlarmNotify) {
	dev := a.registry.Get(alarm.DeviceID)
	if dev == nil {
		slog.Warn("alarm from unknown device", "module", "gb28181", "device", alarm.DeviceID)
		return
	}

	record := a.store.add(AlarmRecord{
		DeviceID:  alarm.DeviceID,
		Priority:  alarm.AlarmPriority,
		Method:    alarm.AlarmMethod,
		Type:      alarm.AlarmType,
		AlarmTime: alarm.AlarmTime,
	})

	slog.Info("alarm notification", "module", "gb28181",
		"alarm_id", record.ID,
		"device", record.DeviceID,
		"priority", record.Priority,
		"method", record.Method,
		"type", record.Type,
		"time", record.AlarmTime)

	if a.bus == nil {
		return
	}
	if err := a.bus.EmitAsync(core.EventAlarm, &core.EventContext{
		Protocol:   "gb28181",
		RemoteAddr: dev.RemoteAddr,
		Extra: map[string]any{
			"alarm_id":    record.ID,
			"device_id":   record.DeviceID,
			"priority":    record.Priority,
			"method":      record.Method,
			"type":        record.Type,
			"alarm_time":  record.AlarmTime,
			"received_at": record.ReceivedAt,
		},
	}); err != nil {
		slog.Warn("alarm event admission failed", "module", "gb28181",
			"device", record.DeviceID, "alarm_id", record.ID, "error", err)
	}
}

// handleSubscribe handles SUBSCRIBE requests for alarm events.
func (a *alarmHandler) handleSubscribe(req *sip.Request, tx sip.ServerTransaction) {
	// Accept subscription — actual notification dispatching happens via MESSAGE.
	resp := sip.NewResponseFromRequest(req, 200, "OK", nil)
	resp.AppendHeader(sip.NewHeader("Expires", "3600"))
	tx.Respond(resp)
}
