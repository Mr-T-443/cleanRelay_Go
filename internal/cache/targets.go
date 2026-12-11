package cache

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	maxRemoteEntryBytes = 512 * 1024
	maxRemoteEntries    = 512
)

// WatchRoot configures one local root path for watching and warming.
type WatchRoot struct {
	Path         string
	Enabled      bool
	Watch        bool
	ExcludeGlobs []string
	MaxDepth     int
}

// RemoteTargetConfig describes opt-in TTL caching metadata for an SSH profile.
type RemoteTargetConfig struct {
	Target       string
	Enabled      bool
	TTLSec       int
	IndexedPaths []WatchRoot
	ExcludeGlobs []string
}

// RootStatus reports live indexing/watching state for a single configured path.
type RootStatus struct {
	Path         string   `json:"path"`
	Enabled      bool     `json:"enabled"`
	Watch        bool     `json:"watch"`
	Status       string   `json:"status"` // watching | indexed | capped | disabled | error
	Files        int      `json:"files"`
	ExcludeGlobs []string `json:"exclude_globs,omitempty"`
	MaxDepth     int      `json:"max_depth,omitempty"`
	Error        string   `json:"error,omitempty"`
}

// TargetCacheMetrics reports isolated per-target cache usage and health.
type TargetCacheMetrics struct {
	Target         string       `json:"target"`
	Mode           string       `json:"mode"` // fsnotify | ttl
	Enabled        bool         `json:"enabled"`
	TTLSec         int          `json:"ttl_sec,omitempty"`
	Files          int          `json:"files"`
	IndexedFiles   int          `json:"indexed_files"`
	BytesUsed      int64        `json:"bytes_used"`
	Hits           int64        `json:"hits"`
	Misses         int64        `json:"misses"`
	HitRatePct     int          `json:"hit_rate"`
	WatchedDirs    int          `json:"watched_dirs,omitempty"`
	WatchTruncated bool         `json:"watch_truncated,omitempty"`
	LastIndexedAt  string       `json:"last_indexed_at,omitempty"`
	Roots          []RootStatus `json:"roots,omitempty"`
}

type rootIndexState struct {
	files    int
	status   string
	errMsg   string
	indexedAt time.Time
}

type remoteCacheEntry struct {
	value     string
	size      int64
	expiresAt time.Time
}

type remoteTargetState struct {
	cfg           RemoteTargetConfig
	entries       map[string]remoteCacheEntry
	bytesUsed     int64
	hits          atomic.Int64
	misses        atomic.Int64
	indexedFiles  int
	lastIndexedAt time.Time
	rootStats     map[string]*rootIndexState
}

// StartWatcherRoots starts a single fsnotify watcher spanning all enabled local WatchRoots.
func (c *WorkspaceCache) StartWatcherRoots(roots []WatchRoot) error {
	c.StopWatcher()
	if len(roots) == 0 {
		return nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	totalDirs, truncated, primary := 0, false, ""
	cleanRoots := make([]WatchRoot, 0, len(roots))
	for _, r := range roots {
		r.Path = filepath.Clean(strings.TrimSpace(r.Path))
		if r.Path == "" {
			continue
		}
		if primary == "" && r.Enabled {
			primary = r.Path
		}
		cleanRoots = append(cleanRoots, r)
		if r.Enabled && r.Watch {
			var trunc bool
			totalDirs, trunc = addWatchSubtreeFiltered(w, r, totalDirs)
			truncated = truncated || trunc
		}
	}
	c.mu.Lock()
	c.watcher = w
	c.watchRoot = primary
	c.watchRoots = cleanRoots
	c.watchedDirs = totalDirs
	c.watchTruncated = truncated
	c.stopCh = make(chan struct{})
	stopCh := c.stopCh
	c.mu.Unlock()
	go c.watchLoop(w, stopCh)
	return nil
}

// RefreshLocalRoots clears local entries and optionally warms all enabled local WatchRoots.
func (c *WorkspaceCache) RefreshLocalRoots(roots []WatchRoot, warm bool) {
	c.mu.Lock()
	c.lru.Init()
	clear(c.files)
	clear(c.dirs)
	clear(c.trees)
	clear(c.localRootStats)
	c.usedBytes.Store(c.remoteBytesLocked())
	c.indexedFiles = 0
	c.watchRoots = slices.Clone(roots)
	c.manualRefreshes.Add(1)
	c.mu.Unlock()

	if !warm {
		return
	}
	totalIndexed := 0
	for _, r := range roots {
		if !r.Enabled || strings.TrimSpace(r.Path) == "" {
			continue
		}
		totalIndexed += c.warmSingleRoot(r)
	}
	c.mu.Lock()
	c.indexedFiles = totalIndexed
	c.lastIndexedAt = time.Now()
	c.mu.Unlock()
}

// RefreshSingleLocalRoot re-scans and warms a single local WatchRoot without clearing other roots.
func (c *WorkspaceCache) RefreshSingleLocalRoot(r WatchRoot) {
	if !r.Enabled || strings.TrimSpace(r.Path) == "" {
		return
	}
	root := filepath.Clean(r.Path)
	c.InvalidatePath(root)
	c.warmSingleRoot(r)
	c.mu.Lock()
	total := 0
	for _, st := range c.localRootStats {
		total += st.files
	}
	c.indexedFiles = total
	c.lastIndexedAt = time.Now()
	c.manualRefreshes.Add(1)
	c.mu.Unlock()
}

func (c *WorkspaceCache) warmSingleRoot(r WatchRoot) int {
	root := filepath.Clean(r.Path)
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		c.setLocalRootState(root, 0, "error", formatRootErr(err))
		return 0
	}
	allFiles, warmList := scanLocalRoot(root, r)
	status := "indexed"
	if r.Watch {
		status = "watching"
	}
	c.mu.Lock()
	c.trees[root] = treeEntry{stamp: extractFileStamp(st), files: allFiles}
	c.localRootStats[root] = &rootIndexState{files: len(allFiles), status: status, indexedAt: time.Now()}
	warmBudget := c.capBytes / 2
	c.mu.Unlock()

	var warmed int64
	for _, f := range warmList {
		if warmBudget > 0 && warmed >= warmBudget {
			break
		}
		if snap, _, gErr := c.GetFile(f, false, 512*1024); gErr == nil {
			warmed += snap.Size
		}
	}
	return len(allFiles)
}

func scanLocalRoot(root string, r WatchRoot) ([]string, []string) {
	var allFiles, warmList []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return nil
		}
		if skip, err := checkWalkSkip(root, p, d, r); skip {
			return err
		}
		if d.IsDir() {
			return nil
		}
		allFiles = append(allFiles, p)
		if !strings.HasPrefix(d.Name(), ".") && len(warmList) < maxWarmFiles {
			warmList = append(warmList, p)
		}
		if len(allFiles) >= maxTreeFiles {
			return filepath.SkipAll
		}
		return nil
	})
	return allFiles, warmList
}

func checkWalkSkip(root, p string, d fs.DirEntry, r WatchRoot) (bool, error) {
	if p == root {
		return false, nil
	}
	name := d.Name()
	if d.IsDir() {
		if SkipDirs[name] || strings.HasPrefix(name, ".") || matchesAnyGlob(name, r.ExcludeGlobs) {
			return true, filepath.SkipDir
		}
		if r.MaxDepth > 0 && pathDepth(root, p) > r.MaxDepth {
			return true, filepath.SkipDir
		}
		return false, nil
	}
	if matchesAnyGlob(name, r.ExcludeGlobs) {
		return true, nil
	}
	return false, nil
}

func addWatchSubtreeFiltered(w *fsnotify.Watcher, r WatchRoot, existing int) (int, bool) {
	count := existing
	truncated := false
	root := filepath.Clean(r.Path)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if skipWatchDir(root, p, d.Name(), r) {
			return filepath.SkipDir
		}
		if count >= maxWatchedDirs {
			truncated = true
			return filepath.SkipAll
		}
		if w.Add(p) == nil {
			count++
		}
		return nil
	})
	return count, truncated
}

func skipWatchDir(root, p, name string, r WatchRoot) bool {
	if p == root {
		return false
	}
	if SkipDirs[name] || strings.HasPrefix(name, ".") || matchesAnyGlob(name, r.ExcludeGlobs) {
		return true
	}
	return r.MaxDepth > 0 && pathDepth(root, p) > r.MaxDepth
}

func pathDepth(root, p string) int {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." {
		return 0
	}
	return strings.Count(filepath.ToSlash(rel), "/") + 1
}

func matchesAnyGlob(name string, globs []string) bool {
	for _, g := range globs {
		if ok, _ := filepath.Match(strings.TrimSpace(g), name); ok {
			return true
		}
	}
	return false
}

func formatRootErr(err error) string {
	if err == nil {
		return "not a directory"
	}
	return err.Error()
}

func (c *WorkspaceCache) setLocalRootState(root string, files int, status, errMsg string) {
	c.mu.Lock()
	c.localRootStats[root] = &rootIndexState{files: files, status: status, errMsg: errMsg, indexedAt: time.Now()}
	c.mu.Unlock()
}

// ConfigureRemoteTargets synchronizes SSH target cache settings with WorkspaceCache.
func (c *WorkspaceCache) ConfigureRemoteTargets(cfgs []RemoteTargetConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make(map[string]bool, len(cfgs))
	for _, cfg := range cfgs {
		key := strings.ToLower(strings.TrimSpace(cfg.Target))
		if key == "" {
			continue
		}
		seen[key] = true
		rt, ok := c.remoteTargets[key]
		if !ok {
			rt = &remoteTargetState{
				entries:   make(map[string]remoteCacheEntry),
				rootStats: make(map[string]*rootIndexState),
			}
			c.remoteTargets[key] = rt
		}
		rt.cfg = cfg
		if !cfg.Enabled {
			c.clearRemoteTargetLocked(rt)
		}
	}
	for key, rt := range c.remoteTargets {
		if !seen[key] {
			c.clearRemoteTargetLocked(rt)
			delete(c.remoteTargets, key)
		}
	}
}

// GetRemote looks up a target-namespaced TTL-cached remote response using an RLock fast path.
func (c *WorkspaceCache) GetRemote(target, key string, forceRefresh bool) (string, bool) {
	if forceRefresh {
		return "", false
	}
	tKey := normalizeTargetKey(target)
	now := time.Now()
	c.mu.RLock()
	rt, ok := c.remoteTargets[tKey]
	if !ok || !rt.cfg.Enabled {
		c.mu.RUnlock()
		return "", false
	}
	ent, found := rt.entries[key]
	if !found {
		rt.misses.Add(1)
		c.mu.RUnlock()
		return "", false
	}
	if !now.After(ent.expiresAt) {
		val := ent.value
		rt.hits.Add(1)
		c.mu.RUnlock()
		c.hits.Add(1)
		return val, true
	}
	c.mu.RUnlock()
	c.expireRemoteKey(tKey, key, now)
	return "", false
}

func (c *WorkspaceCache) expireRemoteKey(tKey, key string, now time.Time) {
	c.mu.Lock()
	if rt, ok := c.remoteTargets[tKey]; ok {
		if ent, found := rt.entries[key]; found && now.After(ent.expiresAt) {
			delete(rt.entries, key)
			rt.bytesUsed -= ent.size
			c.usedBytes.Add(-ent.size)
		}
		rt.misses.Add(1)
	}
	c.mu.Unlock()
}

func normalizeTargetKey(target string) string {
	s := strings.TrimSpace(target)
	for i := range len(s) {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

// PutRemote stores a target-namespaced remote value under the shared global cache budget.
func (c *WorkspaceCache) PutRemote(target, key, value string, ttl time.Duration) {
	size := int64(len(value))
	if size == 0 || size > maxRemoteEntryBytes || ttl <= 0 {
		return
	}
	tKey := normalizeTargetKey(target)
	c.mu.Lock()
	defer c.mu.Unlock()
	rt, ok := c.remoteTargets[tKey]
	if !ok || !rt.cfg.Enabled {
		return
	}
	c.removeRemoteEntryLocked(rt, key)
	if !c.hasRemoteSpaceLocked(rt, size) {
		c.evictExpiredRemoteLocked(rt)
		if !c.hasRemoteSpaceLocked(rt, size) {
			return
		}
	}
	rt.entries[key] = remoteCacheEntry{value: value, size: size, expiresAt: time.Now().Add(ttl)}
	rt.bytesUsed += size
	c.usedBytes.Add(size)
	c.misses.Add(1)
}

func (c *WorkspaceCache) removeRemoteEntryLocked(rt *remoteTargetState, fullKey string) {
	if old, exists := rt.entries[fullKey]; exists {
		rt.bytesUsed -= old.size
		c.usedBytes.Add(-old.size)
		delete(rt.entries, fullKey)
	}
}

func (c *WorkspaceCache) hasRemoteSpaceLocked(rt *remoteTargetState, size int64) bool {
	return len(rt.entries) < maxRemoteEntries && c.usedBytes.Load()+size <= c.capBytes
}

// InvalidateTarget immediately clears all cached entries for one target ("local" or SSH profile).
func (c *WorkspaceCache) InvalidateTarget(target string) {
	tKey := strings.ToLower(strings.TrimSpace(target))
	if tKey == "" || tKey == "local" {
		c.InvalidateIndexes()
		return
	}
	c.mu.Lock()
	if rt, ok := c.remoteTargets[tKey]; ok {
		c.clearRemoteTargetLocked(rt)
	}
	c.mu.Unlock()
}

// RecordRemoteIndex records the result of an on-demand remote tree scan for UI display.
func (c *WorkspaceCache) RecordRemoteIndex(target, root string, files int, errMsg string) {
	tKey := strings.ToLower(strings.TrimSpace(target))
	c.mu.Lock()
	defer c.mu.Unlock()
	rt, ok := c.remoteTargets[tKey]
	if !ok {
		return
	}
	status := "indexed"
	if errMsg != "" {
		status = "error"
	}
	rt.rootStats[root] = &rootIndexState{files: files, status: status, errMsg: errMsg, indexedAt: time.Now()}
	total := 0
	for _, st := range rt.rootStats {
		total += st.files
	}
	rt.indexedFiles = total
	rt.lastIndexedAt = time.Now()
}

func (c *WorkspaceCache) clearRemoteTargetLocked(rt *remoteTargetState) {
	if rt.bytesUsed > 0 {
		c.usedBytes.Add(-rt.bytesUsed)
		rt.bytesUsed = 0
	}
	clear(rt.entries)
}

func (c *WorkspaceCache) evictExpiredRemoteLocked(rt *remoteTargetState) {
	now := time.Now()
	for k, ent := range rt.entries {
		if now.After(ent.expiresAt) {
			delete(rt.entries, k)
			rt.bytesUsed -= ent.size
			c.usedBytes.Add(-ent.size)
		}
	}
}

func (c *WorkspaceCache) remoteBytesLocked() int64 {
	var total int64
	for _, rt := range c.remoteTargets {
		total += rt.bytesUsed
	}
	return total
}

func (c *WorkspaceCache) targetMetricsLocked() []TargetCacheMetrics {
	out := make([]TargetCacheMetrics, 0, 1+len(c.remoteTargets))
	out = append(out, c.buildLocalTargetMetricsLocked())
	keys := make([]string, 0, len(c.remoteTargets))
	for k := range c.remoteTargets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		out = append(out, buildRemoteTargetMetrics(c.remoteTargets[k]))
	}
	return out
}

func (c *WorkspaceCache) buildLocalTargetMetricsLocked() TargetCacheMetrics {
	hits, misses := c.hits.Load(), c.misses.Load()
	rate := 0
	if hits+misses > 0 {
		rate = int((hits * 100) / (hits + misses))
	}
	lastIdx := ""
	if !c.lastIndexedAt.IsZero() {
		lastIdx = c.lastIndexedAt.Format("15:04:05")
	}
	roots := c.buildLocalRootStatusesLocked()
	localBytes := max(int64(0), c.usedBytes.Load()-c.remoteBytesLocked())
	return TargetCacheMetrics{
		Target:         "local",
		Mode:           "fsnotify",
		Enabled:        true,
		Files:          len(c.files),
		IndexedFiles:   c.indexedFiles,
		BytesUsed:      localBytes,
		Hits:           hits,
		Misses:         misses,
		HitRatePct:     rate,
		WatchedDirs:    c.watchedDirs,
		WatchTruncated: c.watchTruncated,
		LastIndexedAt:  lastIdx,
		Roots:          roots,
	}
}

func (c *WorkspaceCache) buildLocalRootStatusesLocked() []RootStatus {
	src := c.watchRoots
	if len(src) == 0 && c.watchRoot != "" {
		src = []WatchRoot{{Path: c.watchRoot, Enabled: true, Watch: true}}
	}
	out := make([]RootStatus, 0, len(src))
	for _, r := range src {
		rs := RootStatus{
			Path: r.Path, Enabled: r.Enabled, Watch: r.Watch,
			ExcludeGlobs: r.ExcludeGlobs, MaxDepth: r.MaxDepth, Status: "disabled",
		}
		if r.Enabled {
			rs.Status = localRootStatus(r, c.watchTruncated, c.localRootStats[r.Path])
			if st := c.localRootStats[r.Path]; st != nil {
				rs.Files = st.files
				rs.Error = st.errMsg
			}
		}
		out = append(out, rs)
	}
	return out
}

func localRootStatus(r WatchRoot, truncated bool, st *rootIndexState) string {
	if st != nil && st.status != "" {
		if st.status == "watching" && truncated {
			return "capped"
		}
		return st.status
	}
	if r.Watch {
		if truncated {
			return "capped"
		}
		return "watching"
	}
	return "indexed"
}

func buildRemoteTargetMetrics(rt *remoteTargetState) TargetCacheMetrics {
	hits, misses := rt.hits.Load(), rt.misses.Load()
	rate := 0
	if hits+misses > 0 {
		rate = int((hits * 100) / (hits + misses))
	}
	lastIdx := ""
	if !rt.lastIndexedAt.IsZero() {
		lastIdx = rt.lastIndexedAt.Format("15:04:05")
	}
	roots := make([]RootStatus, 0, len(rt.cfg.IndexedPaths))
	for _, r := range rt.cfg.IndexedPaths {
		rs := RootStatus{
			Path: r.Path, Enabled: r.Enabled, ExcludeGlobs: r.ExcludeGlobs,
			MaxDepth: r.MaxDepth, Status: "disabled",
		}
		if r.Enabled && rt.cfg.Enabled {
			rs.Status = "indexed"
			if st := rt.rootStats[r.Path]; st != nil {
				rs.Files = st.files
				rs.Status = st.status
				rs.Error = st.errMsg
			}
		}
		roots = append(roots, rs)
	}
	return TargetCacheMetrics{
		Target:        rt.cfg.Target,
		Mode:          "ttl",
		Enabled:       rt.cfg.Enabled,
		TTLSec:        rt.cfg.TTLSec,
		Files:         len(rt.entries),
		IndexedFiles:  rt.indexedFiles,
		BytesUsed:     rt.bytesUsed,
		Hits:          hits,
		Misses:        misses,
		HitRatePct:    rate,
		LastIndexedAt: lastIdx,
		Roots:         roots,
	}
}
