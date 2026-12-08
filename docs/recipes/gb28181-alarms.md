# GB28181 Alarm Handling

Devices send MANSCDP alarm notifications to the server as SIP `MESSAGE` requests with `CmdType: Alarm`. LiveForge validates the sender against the device registry, retains the alarm in a bounded history, and emits an `on_alarm` notification. Alarms from unknown devices are dropped.

LiveForge stores and forwards the alarm. Producing a natural-language description or a snapshot analysis is the job of an external consumer that receives the `on_alarm` webhook; no model runs in-process.

## Retained History

The server keeps the most recent 512 alarms in memory, newest first. Nothing is written to disk, and the buffer is per process.

## Querying

`GET /api/v1/gb28181/alarms` requires `gb28181:read`.

| Parameter | Meaning |
| --- | --- |
| `device_id` | Exact device ID. |
| `method` | Exact `AlarmMethod`. |
| `type` | Exact `AlarmType`. |
| `limit` | 1–512, default `100`. |

```bash
curl -s \
  -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8090/api/v1/gb28181/alarms?device_id=34020000001320000001&limit=20"
```

```json
[
  {
    "id": "42",
    "device_id": "34020000001320000001",
    "priority": "1",
    "method": "5",
    "type": "2",
    "alarm_time": "2026-12-08T10:00:00",
    "received_at": "2026-12-08T10:00:01Z"
  }
]
```

## Notification

Each retained alarm emits `EventAlarm`, mapped by notify to `on_alarm`, with `protocol: gb28181` and the device remote address:

```json
{
  "event": "on_alarm",
  "stream_key": "",
  "protocol": "gb28181",
  "remote_addr": "10.0.0.9:5060",
  "timestamp": 1791453601,
  "extra": {
    "alarm_id": "42",
    "device_id": "34020000001320000001",
    "priority": "1",
    "method": "5",
    "type": "2",
    "alarm_time": "2026-12-08T10:00:00",
    "received_at": "2026-12-08T10:00:01Z"
  }
}
```

A webhook consumer can fetch a snapshot from the device, run vision analysis against it, and correlate the result with `alarm_id`. See [out-of-process media analysis](analysis-backend.md) for the analysis job contract.

## Limits

- The history is a fixed 512-entry ring; older alarms are evicted.
- `priority` is recorded exactly as the device sent it; LiveForge does not filter by priority.
- SUBSCRIBE requests are accepted, but delivery is driven by device `MESSAGE` requests.
