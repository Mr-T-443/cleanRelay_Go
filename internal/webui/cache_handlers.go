package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
	"cleanrelay/internal/telemetry"
)

// SyncCacheTargets aligns WorkspaceCache local watch roots and remote SSH target configs with Store.
func (s *Server) SyncCacheTargets(restartWatcher bool) {
	roots := toWatchRoots(s.store.EffectiveLocalIndexedPaths())
	if restartWatcher {
		_ = s.cache.StartWatcherRoots(roots)
	}
	st := s.store.Get()
	cfgs := make([]cache.RemoteTargetConfig, 0, len(st.SSHProfiles))
	for _, p := range st.SSHProfiles {
		ttl := p.CacheTTLSec
		if ttl <= 0 {
			ttl = 60
		}
		cfgs = append(cfgs, cache.RemoteTargetConfig{
			Target:       p.Name,
			Enabled:      p.CacheEnabled,
			TTLSec:       ttl,
			IndexedPaths: toWatchRoots(p.IndexedPaths),
			ExcludeGlobs: p.ExcludeGlobs,
		})
	}
	s.cache.ConfigureRemoteTargets(cfgs)
}

func toWatchRoots(in []config.IndexedPath) []cache.WatchRoot {
	out := make([]cache.WatchRoot, 0, len(in))
	for _, p := range in {
		out = append(out, cache.WatchRoot{
			Path:         p.Path,
			Enabled:      p.Enabled,
			Watch:        p.Watch,
			ExcludeGlobs: p.ExcludeGlobs,
			MaxDepth:     p.MaxDepth,
		})
	}
	return out
}

func (s *Server) handleCacheTargets(w http.ResponseWriter, _ *http.Request) {
	s.SyncCacheTargets(false)
	writeJSON(w, http.StatusOK, map[string]any{"cache": s.cache.Stats()})
}

func (s *Server) handleCacheTargetConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Target       string               `json:"target"`
		Enabled      *bool                `json:"enabled"`
		TTLSec       *int                 `json:"ttl_sec"`
		IndexedPaths []config.IndexedPath `json:"indexed_paths"`
		ExcludeGlobs []string             `json:"exclude_globs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	target := strings.TrimSpace(body.Target)
	if target == "" || strings.EqualFold(target, "local") {
		if err := s.store.SetIndexedPaths(body.IndexedPaths); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.SyncCacheTargets(true)
		go func() {
			s.cache.RefreshLocalRoots(toWatchRoots(s.store.EffectiveLocalIndexedPaths()), true)
			s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: s.cache.Stats()})
		}()
		writeJSON(w, http.StatusOK, map[string]any{"cache": s.cache.Stats(), "settings": s.store.Redacted()})
		return
	}
	if _, err := s.store.UpdateSSHProfileCache(target, body.Enabled, body.TTLSec, body.IndexedPaths, body.ExcludeGlobs); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.SyncCacheTargets(false)
	m := s.cache.Stats()
	s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
	writeJSON(w, http.StatusOK, map[string]any{"cache": m, "settings": s.store.Redacted()})
}

func (s *Server) handleCacheTargetRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Target string `json:"target"`
		Path   string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	target := strings.TrimSpace(body.Target)
	if target == "" || strings.EqualFold(target, "local") {
		s.refreshLocalCacheTarget(strings.TrimSpace(body.Path))
		m := s.cache.Stats()
		s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
		writeJSON(w, http.StatusOK, map[string]any{"cache": m})
		return
	}
	s.refreshRemoteCacheTarget(r.Context(), target, strings.TrimSpace(body.Path))
	m := s.cache.Stats()
	s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
	writeJSON(w, http.StatusOK, map[string]any{"cache": m})
}

func (s *Server) refreshLocalCacheTarget(onlyPath string) {
	roots := toWatchRoots(s.store.EffectiveLocalIndexedPaths())
	if onlyPath != "" {
		for _, r := range roots {
			if r.Path == onlyPath {
				s.cache.RefreshSingleLocalRoot(r)
				return
			}
		}
	}
	s.cache.RefreshLocalRoots(roots, true)
}

func (s *Server) refreshRemoteCacheTarget(ctx context.Context, target, onlyPath string) {
	prof, ok := s.store.LookupSSHProfile(target)
	if !ok {
		return
	}
	s.SyncCacheTargets(false)
	s.cache.InvalidateTarget(target)
	paths := effectiveRemoteIndexPaths(prof)
	ttl := time.Duration(max(5, prof.CacheTTLSec)) * time.Second
	for _, p := range paths {
		if !p.Enabled || (onlyPath != "" && p.Path != onlyPath) {
			continue
		}
		s.indexRemotePath(ctx, target, prof.CacheEnabled, ttl, p)
	}
}

func effectiveRemoteIndexPaths(prof config.SSHProfile) []config.IndexedPath {
	if len(prof.IndexedPaths) > 0 {
		return prof.IndexedPaths
	}
	if prof.DefaultCWD != "" {
		return []config.IndexedPath{{Path: prof.DefaultCWD, Enabled: true}}
	}
	return nil
}

func (s *Server) indexRemotePath(ctx context.Context, target string, cacheOn bool, ttl time.Duration, p config.IndexedPath) {
	depth := p.MaxDepth
	if depth <= 0 {
		depth = 4
	}
	out, err := s.exec.RemoteRead(ctx, target, p.Path, 0, 0, false, true, depth, false)
	if err != nil {
		s.cache.RecordRemoteIndex(target, p.Path, 0, err.Error())
		return
	}
	s.cache.RecordRemoteIndex(target, p.Path, countTreeLines(out), "")
	if cacheOn {
		s.cache.PutRemote(target, "tree:"+p.Path, out, ttl)
	}
}

func countTreeLines(out string) int {
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func (s *Server) handleCacheTargetClear(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	target := strings.TrimSpace(body.Target)
	if target == "" || strings.EqualFold(target, "local") {
		s.cache.RefreshLocalRoots(toWatchRoots(s.store.EffectiveLocalIndexedPaths()), false)
	} else {
		s.cache.InvalidateTarget(target)
	}
	m := s.cache.Stats()
	s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
	writeJSON(w, http.StatusOK, map[string]any{"cache": m})
}

func (s *Server) handlePickCachePath(w http.ResponseWriter, r *http.Request) {
	if !s.picking.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "busy"})
		return
	}
	defer s.picking.Store(false)
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	picked, err := pickNativeFolder(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "path": picked})
}
