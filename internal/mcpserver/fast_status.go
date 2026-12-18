package mcpserver

import (
	"strconv"

	"cleanrelay/internal/history"
	"cleanrelay/internal/telemetry"
)

// appendManageStatusJSON encodes manageStatusResponse directly without reflection.
func appendManageStatusJSON(dst []byte, p *manageStatusResponse) []byte {
	dst = append(dst, `{"service":`...)
	dst = appendFastJSONString(dst, p.Service)
	dst = append(dst, `,"version":`...)
	dst = appendFastJSONString(dst, p.Version)
	dst = append(dst, `,"mode":`...)
	dst = appendFastJSONString(dst, string(p.Mode))
	dst = append(dst, `,"project_root":`...)
	dst = appendFastJSONString(dst, p.ProjectRoot)
	dst = append(dst, `,"folder_jail":`...)
	dst = strconv.AppendBool(dst, p.FolderJail)
	dst = append(dst, `,"allow_sudo":`...)
	dst = strconv.AppendBool(dst, p.AllowSudo)
	dst = append(dst, `,"active_sessions":`...)
	dst = strconv.AppendInt(dst, int64(p.ActiveSessions), 10)
	dst = append(dst, `,"terminals":`...)
	dst = strconv.AppendInt(dst, int64(p.Terminals), 10)
	dst = append(dst, `,"ssh_profiles":`...)
	dst = strconv.AppendInt(dst, int64(p.SSHProfiles), 10)
	dst = append(dst, `,"stats":`...)
	dst = appendTelemetryStatsJSON(dst, &p.Stats)
	if p.History != nil {
		dst = append(dst, `,"history":`...)
		dst = appendHistoryStatsJSON(dst, p.History)
	}
	return append(dst, '}')
}

func appendJSONStringArray(dst []byte, vals []string) []byte {
	dst = append(dst, '[')
	for i, v := range vals {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendFastJSONString(dst, v)
	}
	return append(dst, ']')
}

func appendTelemetryStatsJSON(dst []byte, s *telemetry.StatsSnapshot) []byte {
	dst = append(dst, `{"total_calls":`...)
	dst = strconv.AppendInt(dst, s.TotalCalls, 10)
	dst = append(dst, `,"total_errors":`...)
	dst = strconv.AppendInt(dst, s.TotalErrors, 10)
	dst = append(dst, `,"total_blocked":`...)
	dst = strconv.AppendInt(dst, s.TotalBlocked, 10)
	dst = append(dst, `,"total_denied":`...)
	dst = strconv.AppendInt(dst, s.TotalDenied, 10)
	dst = append(dst, `,"safety_blocks":`...)
	dst = strconv.AppendInt(dst, s.SafetyBlocks, 10)
	dst = append(dst, `,"uptime_sec":`...)
	dst = strconv.AppendInt(dst, s.UptimeSec, 10)
	dst = append(dst, `,"error_rate_pct":`...)
	dst = strconv.AppendFloat(dst, s.ErrorRatePct, 'g', -1, 64)
	dst = append(dst, `,"avg_latency_ms":`...)
	dst = strconv.AppendInt(dst, s.AvgLatencyMs, 10)
	dst = append(dst, `,"total_req_bytes":`...)
	dst = strconv.AppendInt(dst, s.TotalReqBytes, 10)
	dst = append(dst, `,"total_resp_bytes":`...)
	dst = strconv.AppendInt(dst, s.TotalRespBytes, 10)
	return appendTelemetryTokenStatsJSON(dst, s)
}

func appendTelemetryTokenStatsJSON(dst []byte, s *telemetry.StatsSnapshot) []byte {
	dst = append(dst, `,"total_tokens":`...)
	dst = strconv.AppendInt(dst, s.TotalTokens, 10)
	dst = append(dst, `,"total_input_tokens":`...)
	dst = strconv.AppendInt(dst, s.TotalInputTokens, 10)
	dst = append(dst, `,"total_output_tokens":`...)
	dst = strconv.AppendInt(dst, s.TotalOutputTokens, 10)
	dst = append(dst, `,"actual_input_tokens":`...)
	dst = strconv.AppendInt(dst, s.ActualInputTokens, 10)
	dst = append(dst, `,"actual_output_tokens":`...)
	dst = strconv.AppendInt(dst, s.ActualOutputTokens, 10)
	dst = append(dst, `,"estimated_input_tokens":`...)
	dst = strconv.AppendInt(dst, s.EstimatedInputTokens, 10)
	dst = append(dst, `,"estimated_output_tokens":`...)
	dst = strconv.AppendInt(dst, s.EstimatedOutputTokens, 10)
	dst = append(dst, `,"total_cost_usd":`...)
	dst = strconv.AppendFloat(dst, s.TotalCostUSD, 'g', -1, 64)
	return append(dst, '}')
}

func appendHistoryStatsJSON(dst []byte, h *history.Stats) []byte {
	dst = append(dst, `{"enabled":`...)
	dst = strconv.AppendBool(dst, h.Enabled)
	dst = append(dst, `,"storage_format":`...)
	dst = appendFastJSONString(dst, h.StorageFormat)
	dst = append(dst, `,"db_path":`...)
	dst = appendFastJSONString(dst, h.DBPath)
	dst = append(dst, `,"segment_files":`...)
	dst = strconv.AppendInt(dst, int64(h.SegmentFiles), 10)
	dst = append(dst, `,"total_sessions":`...)
	dst = strconv.AppendInt(dst, h.TotalSessions, 10)
	dst = append(dst, `,"total_entries":`...)
	dst = strconv.AppendInt(dst, h.TotalEntries, 10)
	dst = append(dst, `,"error_entries":`...)
	dst = strconv.AppendInt(dst, h.ErrorEntries, 10)
	dst = append(dst, `,"elevated_count":`...)
	dst = strconv.AppendInt(dst, h.ElevatedCount, 10)
	dst = append(dst, `,"write_errors":`...)
	dst = strconv.AppendInt(dst, h.WriteErrors, 10)
	dst = append(dst, `,"inbox_messages":`...)
	dst = strconv.AppendInt(dst, h.InboxMessages, 10)
	dst = append(dst, `,"db_bytes":`...)
	dst = strconv.AppendInt(dst, h.DBBytes, 10)
	return append(dst, '}')
}
