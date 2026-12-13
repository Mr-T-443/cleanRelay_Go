package mcpserver

import (
	"strconv"

	"cleanrelay/internal/cache"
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
	dst = append(dst, `,"cache":`...)
	dst = appendCacheMetricsJSON(dst, &p.Cache)
	dst = append(dst, `,"stats":`...)
	dst = appendTelemetryStatsJSON(dst, &p.Stats)
	if p.History != nil {
		dst = append(dst, `,"history":`...)
		dst = appendHistoryStatsJSON(dst, p.History)
	}
	return append(dst, '}')
}

func appendCacheMetricsJSON(dst []byte, c *cache.Metrics) []byte {
	dst = append(dst, `{"files":`...)
	dst = strconv.AppendInt(dst, int64(c.FilesCached), 10)
	dst = append(dst, `,"dirs":`...)
	dst = strconv.AppendInt(dst, int64(c.DirsCached), 10)
	dst = append(dst, `,"trees":`...)
	dst = strconv.AppendInt(dst, int64(c.TreeRoots), 10)
	dst = append(dst, `,"indexed_files":`...)
	dst = strconv.AppendInt(dst, int64(c.IndexedFiles), 10)
	if c.WatchRoot != "" {
		dst = append(dst, `,"watch_root":`...)
		dst = appendFastJSONString(dst, c.WatchRoot)
	}
	dst = append(dst, `,"watched_dirs":`...)
	dst = strconv.AppendInt(dst, int64(c.WatchedDirs), 10)
	dst = append(dst, `,"watch_truncated":`...)
	dst = strconv.AppendBool(dst, c.WatchTruncated)
	if c.LastIndexedAt != "" {
		dst = append(dst, `,"last_indexed_at":`...)
		dst = appendFastJSONString(dst, c.LastIndexedAt)
	}
	dst = appendCacheMetricsCountersJSON(dst, c)
	dst = append(dst, `,"hot_files":`...)
	dst = appendHotFilesJSON(dst, c.HotFiles)
	if len(c.Targets) > 0 {
		dst = append(dst, `,"targets":`...)
		dst = appendCacheTargetsJSON(dst, c.Targets)
	}
	return append(dst, '}')
}

func appendCacheMetricsCountersJSON(dst []byte, c *cache.Metrics) []byte {
	dst = append(dst, `,"bytes_used":`...)
	dst = strconv.AppendInt(dst, c.BytesUsed, 10)
	dst = append(dst, `,"bytes_cap":`...)
	dst = strconv.AppendInt(dst, c.BytesCap, 10)
	dst = append(dst, `,"hits":`...)
	dst = strconv.AppendInt(dst, c.Hits, 10)
	dst = append(dst, `,"misses":`...)
	dst = strconv.AppendInt(dst, c.Misses, 10)
	dst = append(dst, `,"hit_rate":`...)
	dst = strconv.AppendInt(dst, int64(c.HitRatePct), 10)
	dst = append(dst, `,"evictions":`...)
	dst = strconv.AppendInt(dst, c.Evictions, 10)
	dst = append(dst, `,"auto_invalidations":`...)
	dst = strconv.AppendInt(dst, c.AutoInvalidations, 10)
	dst = append(dst, `,"stale_bypassed":`...)
	dst = strconv.AppendInt(dst, c.StaleBypassed, 10)
	dst = append(dst, `,"manual_refreshes":`...)
	dst = strconv.AppendInt(dst, c.ManualRefreshes, 10)
	dst = append(dst, `,"avg_hit_us":`...)
	dst = strconv.AppendInt(dst, c.AvgHitUs, 10)
	dst = append(dst, `,"avg_miss_us":`...)
	dst = strconv.AppendInt(dst, c.AvgMissUs, 10)
	dst = append(dst, `,"watcher_active":`...)
	return strconv.AppendBool(dst, c.WatcherActive)
}

func appendHotFilesJSON(dst []byte, list []cache.HotFile) []byte {
	if list == nil {
		return append(dst, "null"...)
	}
	dst = append(dst, '[')
	for i := range list {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, `{"path":`...)
		dst = appendFastJSONString(dst, list[i].Path)
		dst = append(dst, `,"hits":`...)
		dst = strconv.AppendInt(dst, list[i].Hits, 10)
		dst = append(dst, `,"bytes":`...)
		dst = strconv.AppendInt(dst, list[i].Bytes, 10)
		dst = append(dst, '}')
	}
	return append(dst, ']')
}

func appendCacheTargetsJSON(dst []byte, targets []cache.TargetCacheMetrics) []byte {
	dst = append(dst, '[')
	for i := range targets {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendSingleTargetCacheJSON(dst, &targets[i])
	}
	return append(dst, ']')
}

func appendSingleTargetCacheJSON(dst []byte, t *cache.TargetCacheMetrics) []byte {
	dst = append(dst, `{"target":`...)
	dst = appendFastJSONString(dst, t.Target)
	dst = append(dst, `,"mode":`...)
	dst = appendFastJSONString(dst, t.Mode)
	dst = append(dst, `,"enabled":`...)
	dst = strconv.AppendBool(dst, t.Enabled)
	if t.TTLSec != 0 {
		dst = append(dst, `,"ttl_sec":`...)
		dst = strconv.AppendInt(dst, int64(t.TTLSec), 10)
	}
	dst = append(dst, `,"files":`...)
	dst = strconv.AppendInt(dst, int64(t.Files), 10)
	dst = append(dst, `,"indexed_files":`...)
	dst = strconv.AppendInt(dst, int64(t.IndexedFiles), 10)
	dst = append(dst, `,"bytes_used":`...)
	dst = strconv.AppendInt(dst, t.BytesUsed, 10)
	dst = append(dst, `,"hits":`...)
	dst = strconv.AppendInt(dst, t.Hits, 10)
	dst = append(dst, `,"misses":`...)
	dst = strconv.AppendInt(dst, t.Misses, 10)
	dst = append(dst, `,"hit_rate":`...)
	dst = strconv.AppendInt(dst, int64(t.HitRatePct), 10)
	dst = appendTargetCacheOptionalsJSON(dst, t)
	return append(dst, '}')
}

func appendTargetCacheOptionalsJSON(dst []byte, t *cache.TargetCacheMetrics) []byte {
	if t.WatchedDirs != 0 {
		dst = append(dst, `,"watched_dirs":`...)
		dst = strconv.AppendInt(dst, int64(t.WatchedDirs), 10)
	}
	if t.WatchTruncated {
		dst = append(dst, `,"watch_truncated":true`...)
	}
	if t.LastIndexedAt != "" {
		dst = append(dst, `,"last_indexed_at":`...)
		dst = appendFastJSONString(dst, t.LastIndexedAt)
	}
	if len(t.Roots) > 0 {
		dst = append(dst, `,"roots":`...)
		dst = appendRootStatusesJSON(dst, t.Roots)
	}
	return dst
}

func appendRootStatusesJSON(dst []byte, roots []cache.RootStatus) []byte {
	dst = append(dst, '[')
	for i := range roots {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendSingleRootStatusJSON(dst, &roots[i])
	}
	return append(dst, ']')
}

func appendSingleRootStatusJSON(dst []byte, r *cache.RootStatus) []byte {
	dst = append(dst, `{"path":`...)
	dst = appendFastJSONString(dst, r.Path)
	dst = append(dst, `,"enabled":`...)
	dst = strconv.AppendBool(dst, r.Enabled)
	dst = append(dst, `,"watch":`...)
	dst = strconv.AppendBool(dst, r.Watch)
	dst = append(dst, `,"status":`...)
	dst = appendFastJSONString(dst, r.Status)
	dst = append(dst, `,"files":`...)
	dst = strconv.AppendInt(dst, int64(r.Files), 10)
	if len(r.ExcludeGlobs) > 0 {
		dst = append(dst, `,"exclude_globs":`...)
		dst = appendJSONStringArray(dst, r.ExcludeGlobs)
	}
	if r.MaxDepth != 0 {
		dst = append(dst, `,"max_depth":`...)
		dst = strconv.AppendInt(dst, int64(r.MaxDepth), 10)
	}
	if r.Error != "" {
		dst = append(dst, `,"error":`...)
		dst = appendFastJSONString(dst, r.Error)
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
