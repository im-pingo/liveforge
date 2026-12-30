package billing

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/im-pingo/liveforge/core"
)

func registerAPI(s *core.Server, m *Module) {
	s.RegisterAPIHandler("GET "+apiPrefix+"/status",
		core.WithAPIPermission("billing:read", http.HandlerFunc(m.handleStatus)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/usage",
		core.WithAPIPermission("billing:read", http.HandlerFunc(m.handleUsage)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/usage.csv",
		core.WithAPIPermission("billing:read", http.HandlerFunc(m.handleUsageCSV)))
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, m.Status())
}

func (m *Module) handleUsage(w http.ResponseWriter, r *http.Request) {
	view, err := m.queryPeriodView(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

var billingCSVHeader = []string{
	"period", "currency", "tenant", "plan",
	"publisher_seconds", "subscriber_seconds", "voice_seconds", "analyze_bytes", "capture_bytes",
	"publisher_charge_micros", "subscriber_charge_micros", "voice_charge_micros", "analyze_charge_micros", "capture_charge_micros",
	"base_fee_micros", "usage_micros", "total_micros",
}

func (m *Module) handleUsageCSV(w http.ResponseWriter, r *http.Request) {
	view, err := m.queryPeriodView(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="billing-`+view.Period+`.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	writer := csv.NewWriter(w)
	_ = writer.Write(billingCSVHeader)
	for _, stmt := range view.Statements {
		record := []string{
			view.Period, view.Currency, stmt.Tenant, stmt.Plan,
			formatInt(stmt.Usage.PublisherSeconds), formatInt(stmt.Usage.SubscriberSeconds), formatInt(stmt.Usage.VoiceSeconds),
			formatInt(stmt.Usage.AnalyzeBytes), formatInt(stmt.Usage.CaptureBytes),
			formatInt(stmt.Charges.PublisherHours.Micros), formatInt(stmt.Charges.SubscriberHours.Micros), formatInt(stmt.Charges.VoiceHours.Micros),
			formatInt(stmt.Charges.AnalyzeGiB.Micros), formatInt(stmt.Charges.CaptureGiB.Micros),
			formatInt(stmt.BaseFeeMicros), formatInt(stmt.UsageMicros), formatInt(stmt.TotalMicros),
		}
		_ = writer.Write(record)
	}
	writer.Flush()
}

func formatInt(value int64) string {
	return strconv.FormatInt(value, 10)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
