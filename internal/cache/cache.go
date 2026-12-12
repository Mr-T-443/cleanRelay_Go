package cache

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	maxCachedFileBytes = 4 * 1024 * 1024
	maxTreeFiles       = 8000
	maxWarmFiles       = 500
	maxWatchedDirs     = 2048
	sweepInterval      = 15 * time.Second
	debounceInterval   = 60 * time.Millisecond
)

var SkipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".venv":        true,
	"__pycache__":  true,
	"dist":         true,
	"build":        true,
	".next":        true,
	"target":       true,
}

type FileSnapshot struct {
	Raw      []byte
	IsBinary bool
	Lines    []string
	Size     int64
	MtimeNs  int64
	SHA256   string
	stamp    fileStamp
}

type HotFile struct {
	Path  string `json:"path"`
	Hits  int64  `json:"hits"`
	Bytes int64  `json:"bytes"`
}

type Metrics struct {
	FilesCached       int       `json:"files"`
	DirsCached        int       `json:"dirs"`
	TreeRoots         int       `json:"trees"`
	IndexedFiles      int       `json:"indexed_files"`
	WatchRoot         string    `json:"watch_root,omitempty"`
	WatchedDirs       int       `json:"watched_dirs"`
	WatchTruncated    bool      `json:"watch_truncated"`
	LastIndexedAt     string    `json:"last_indexed_at,omitempty"`
	BytesUsed         int64     `json:"bytes_used"`
	BytesCap          int64     `json:"bytes_cap"`
	Hits              int64     `json:"hits"`
	Misses            int64     `json:"misses"`
	HitRatePct        int       `json:"hit_rate"`
	Evictions         int64     `json:"evictions"`
	AutoInvalidations int64     `json:"auto_invalidations"`
	StaleBypassed     int64     `json:"stale_bypassed"`
	ManualRefreshes   int64     `json:"manual_refreshes"`
	AvgHitUs          int64     `json:"avg_hit_us"`
	AvgMissUs         int64     `json:"avg_miss_us"`
	WatcherActive     bool                 `json:"watcher_active"`
	HotFiles          []HotFile            `json:"hot_files"`
	Targets           []TargetCacheMetrics `json:"targets,omitempty"`
}

type fileNode struct {
	key  string
	snap FileSnapshot
	hits atomic.Int64
}

type dirEntry struct {
	stamp fileStamp
	text  string
}

type treeEntry struct {
	stamp fileStamp
	files []string
}

type WorkspaceCache struct {
	mu                sync.RWMutex
	capBytes          int64
	usedBytes         atomic.Int64
	lru               *list.List
	files             map[string]*list.Element
	dirs              map[string]dirEntry
	trees             map[string]treeEntry
	hits              atomic.Int64
	misses            atomic.Int64
	evictions         atomic.Int64
	autoInvalidations atomic.Int64
	staleBypassed     atomic.Int64
	manualRefreshes   atomic.Int64
	hitNsTotal        atomic.Int64
	missNsTotal       atomic.Int64
	indexedFiles      int
	lastIndexedAt     time.Time

	watcher        *fsnotify.Watcher
	watchRoot      string
	watchRoots     []WatchRoot
	watchedDirs    int
	watchTruncated bool
	stopCh         chan struct{}
	onAutoRefresh  func(count int)

	localRootStats map[string]*rootIndexState
	remoteTargets  map[string]*remoteTargetState
}

func New(cacheMB int, onAutoRefresh func(int)) *WorkspaceCache {
	if cacheMB <= 0 {
		cacheMB = 64
	}
	return &WorkspaceCache{
		capBytes:       int64(cacheMB) * 1024 * 1024,
		lru:            list.New(),
		files:          make(map[string]*list.Element),
		dirs:           make(map[string]dirEntry),
		trees:          make(map[string]treeEntry),
		localRootStats: make(map[string]*rootIndexState),
		remoteTargets:  make(map[string]*remoteTargetState),
		onAutoRefresh:  onAutoRefresh,
	}
}

func (c *WorkspaceCache) StartWatcher(root string) error {
	c.StopWatcher()
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	cleanRoot := filepath.Clean(root)
	count, truncated := addWatchSubtree(w, cleanRoot, 0)
	c.mu.Lock()
	c.watcher = w
	c.watchRoot = cleanRoot
	c.watchedDirs = count
	c.watchTruncated = truncated
	c.stopCh = make(chan struct{})
	stopCh := c.stopCh
	c.mu.Unlock()

	go c.watchLoop(w, stopCh)
	return nil
}

func (c *WorkspaceCache) StopWatcher() {
	c.mu.Lock()
	stop := c.stopCh
	w := c.watcher
	c.stopCh = nil
	c.watcher = nil
	c.watchedDirs = 0
	c.watchTruncated = false
	c.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	if w != nil {
		_ = w.Close()
	}
}

func (c *WorkspaceCache) GetFile(path string, forceRefresh bool, maxBytes int64) (FileSnapshot, bool, error) {
	return c.getFileInternal(path, nil, forceRefresh, maxBytes, true)
}

// GetFileWithStat retrieves a cached or fresh FileSnapshot reusing an existing os.FileInfo.
// Validates full (Dev, Ino, Size, MtimeNs, CtimeNs, Mode) metadata and guards against
// coarse-second filesystem races and mid-write torn reads.
func (c *WorkspaceCache) GetFileWithStat(path string, st os.FileInfo, forceRefresh bool, maxBytes int64) (FileSnapshot, bool, error) {
	return c.getFileInternal(path, st, forceRefresh, maxBytes, true)
}

// PeekRaw returns validated cached bytes+lines if present, or reads raw bytes from disk.
// Populates the cache only when there is free headroom (<75% cap) so bulk search scans
// accelerate repeated searches without ever evicting hot files.
func (c *WorkspaceCache) PeekRaw(path string, forceRefresh bool, maxBytes int64) ([]byte, []string, bool, bool, error) {
	t0 := time.Now()
	stamp, err := statRegularFile(path, nil, maxBytes)
	if err != nil {
		return nil, nil, false, false, err
	}
	if !forceRefresh && !isCoarseRacyStamp(stamp, t0) {
		if snap, ok := c.tryFileHit(path, stamp, t0); ok {
			return snap.Raw, snap.Lines, snap.IsBinary, true, nil
		}
	}
	raw, finalStamp, cacheable, err := readFileConsistent(path, maxBytes)
	if err != nil {
		return nil, nil, false, false, err
	}
	if cacheable && !isCoarseRacyStamp(finalStamp, time.Now()) && c.hasHeadroom(int64(len(raw))) {
		snap := buildFileSnapshot(raw, finalStamp)
		c.storeFile(path, snap, time.Since(t0).Nanoseconds())
		return snap.Raw, snap.Lines, snap.IsBinary, false, nil
	}
	return raw, nil, isBinaryBytes(raw), false, nil
}

func statRegularFile(path string, st os.FileInfo, maxBytes int64) (fileStamp, error) {
	return statRegularStamp(path, st, maxBytes)
}

func (c *WorkspaceCache) hasHeadroom(size int64) bool {
	if size > maxCachedFileBytes {
		return false
	}
	return c.usedBytes.Load()+size <= (c.capBytes*3)/4
}

func (c *WorkspaceCache) getFileInternal(path string, st os.FileInfo, forceRefresh bool, maxBytes int64, populate bool) (FileSnapshot, bool, error) {
	t0 := time.Now()
	stamp, err := statRegularFile(path, st, maxBytes)
	if err != nil {
		return FileSnapshot{}, false, err
	}
	if snap, hit := c.tryFreshHit(path, stamp, forceRefresh, t0); hit {
		return snap, true, nil
	}
	raw, finalStamp, cacheable, err := readFileConsistent(path, maxBytes)
	if err != nil {
		return FileSnapshot{}, false, err
	}
	snap := buildFileSnapshot(raw, finalStamp)
	c.finishFileRead(path, snap, finalStamp, populate && cacheable, time.Since(t0).Nanoseconds())
	return snap, false, nil
}

func (c *WorkspaceCache) tryFreshHit(path string, stamp fileStamp, forceRefresh bool, t0 time.Time) (FileSnapshot, bool) {
	if isCoarseRacyStamp(stamp, t0) {
		c.bumpStaleBypass()
		return FileSnapshot{}, false
	}
	if forceRefresh {
		return FileSnapshot{}, false
	}
	return c.tryFileHit(path, stamp, t0)
}

func (c *WorkspaceCache) finishFileRead(path string, snap FileSnapshot, stamp fileStamp, cacheable bool, elapsedNs int64) {
	if cacheable && !isCoarseRacyStamp(stamp, time.Now()) {
		c.storeFile(path, snap, elapsedNs)
		return
	}
	c.recordMissOnly(elapsedNs)
}

func isCoarseRacyStamp(st fileStamp, now time.Time) bool {
	if st.MtimeNs <= 0 || st.MtimeNs%1_000_000_000 != 0 {
		return false
	}
	age := now.Sub(time.Unix(0, st.MtimeNs))
	return age >= -time.Second && age < 1500*time.Millisecond
}

func readFileConsistent(path string, maxBytes int64) ([]byte, fileStamp, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fileStamp{}, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fileStamp{}, false, err
	}
	stamp, err := statRegularFile(path, st, maxBytes)
	if err != nil {
		return nil, fileStamp{}, false, err
	}
	raw, err := readAllBounded(f, maxBytes)
	if err != nil {
		return nil, fileStamp{}, false, err
	}
	cacheable := int64(len(raw)) == stamp.Size && verifyUnchanged(path, stamp)
	return raw, stamp, cacheable, nil
}

func readAllBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return io.ReadAll(r)
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err == nil && int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("file too large (>%d bytes)", maxBytes)
	}
	return raw, err
}

func verifyUnchanged(path string, want fileStamp) bool {
	post, _, err := statFileStamp(path)
	return err == nil && post == want
}

func (c *WorkspaceCache) bumpStaleBypass() {
	c.staleBypassed.Add(1)
}

func (c *WorkspaceCache) recordMissOnly(elapsedNs int64) {
	c.misses.Add(1)
	c.missNsTotal.Add(elapsedNs)
}

func (c *WorkspaceCache) tryFileHit(path string, stamp fileStamp, t0 time.Time) (FileSnapshot, bool) {
	c.mu.RLock()
	el, ok := c.files[path]
	if !ok {
		c.mu.RUnlock()
		return FileSnapshot{}, false
	}
	node := el.Value.(*fileNode)
	if node.snap.stamp != stamp {
		c.mu.RUnlock()
		c.staleBypassed.Add(1)
		return FileSnapshot{}, false
	}
	snap := node.snap
	needPromote := c.usedBytes.Load() >= c.capBytes/2 && el != c.lru.Front()
	node.hits.Add(1)
	c.mu.RUnlock()

	if needPromote {
		c.promoteElement(path)
	}
	c.hits.Add(1)
	c.hitNsTotal.Add(time.Since(t0).Nanoseconds())
	return snap, true
}

func (c *WorkspaceCache) promoteElement(path string) {
	c.mu.Lock()
	if el, ok := c.files[path]; ok {
		c.lru.MoveToFront(el)
	}
	c.mu.Unlock()
}

func (c *WorkspaceCache) storeFile(path string, snap FileSnapshot, elapsedNs int64) {
	c.misses.Add(1)
	c.missNsTotal.Add(elapsedNs)
	if snap.Size > maxCachedFileBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeFileLocked(path)
	for c.lru.Len() > 0 && c.usedBytes.Load()+snap.Size > c.capBytes {
		back := c.lru.Back()
		old := back.Value.(*fileNode)
		c.lru.Remove(back)
		delete(c.files, old.key)
		c.usedBytes.Add(-old.snap.Size)
		c.evictions.Add(1)
	}
	node := &fileNode{key: path, snap: snap}
	node.hits.Store(1)
	el := c.lru.PushFront(node)
	c.files[path] = el
	c.usedBytes.Add(snap.Size)
}

func (c *WorkspaceCache) GetDir(path string, forceRefresh bool, buildFn func() (string, error)) (string, bool, error) {
	t0 := time.Now()
	st, err := os.Stat(path)
	if err != nil {
		return "", false, err
	}
	stamp := extractFileStamp(st)
	if !forceRefresh && c.canTrustWatcher(path) {
		c.mu.RLock()
		ent, ok := c.dirs[path]
		c.mu.RUnlock()
		if ok && ent.stamp == stamp {
			c.hits.Add(1)
			c.hitNsTotal.Add(time.Since(t0).Nanoseconds())
			return ent.text, true, nil
		}
	}
	txt, err := buildFn()
	if err != nil {
		return "", false, err
	}
	c.misses.Add(1)
	c.missNsTotal.Add(time.Since(t0).Nanoseconds())
	c.mu.Lock()
	if c.watcher != nil {
		c.dirs[path] = dirEntry{stamp: stamp, text: txt}
	}
	c.mu.Unlock()
	return txt, false, nil
}

func (c *WorkspaceCache) GetTree(root string, forceRefresh bool, buildFn func() ([]string, error)) ([]string, bool, error) {
	t0 := time.Now()
	st, err := os.Stat(root)
	if err != nil {
		return nil, false, err
	}
	stamp := extractFileStamp(st)
	trusted := c.canTrustWatcher(root)
	if !forceRefresh && trusted {
		c.mu.RLock()
		ent, ok := c.trees[root]
		var out []string
		hit := ok && ent.stamp == stamp
		if hit {
			out = slices.Clone(ent.files)
		}
		c.mu.RUnlock()
		if hit {
			c.hits.Add(1)
			c.hitNsTotal.Add(time.Since(t0).Nanoseconds())
			return out, true, nil
		}
	}
	files, err := buildFn()
	if err != nil {
		return nil, false, err
	}
	c.misses.Add(1)
	c.missNsTotal.Add(time.Since(t0).Nanoseconds())
	if trusted {
		c.mu.Lock()
		c.trees[root] = treeEntry{stamp: stamp, files: slices.Clone(files)}
		if filepath.Clean(root) == c.watchRoot {
			c.indexedFiles = len(files)
			c.lastIndexedAt = time.Now()
		}
		c.mu.Unlock()
	}
	return files, false, nil
}

func (c *WorkspaceCache) canTrustWatcher(target string) bool {
	c.mu.RLock()
	active := c.watcher != nil
	truncated := c.watchTruncated
	root := c.watchRoot
	c.mu.RUnlock()
	if !active || truncated || root == "" {
		return false
	}
	clean := filepath.Clean(target)
	if clean == root {
		return true
	}
	return strings.HasPrefix(clean, root+string(filepath.Separator))
}

// InvalidateIndexes clears cached directory listings and file trees without wiping
// the file LRU cache (whose entries are individually validated by live stat metadata).
func (c *WorkspaceCache) InvalidateIndexes() {
	c.mu.Lock()
	clear(c.dirs)
	clear(c.trees)
	c.mu.Unlock()
}

func (c *WorkspaceCache) InvalidatePath(path string) {
	clean := filepath.Clean(path)
	parent := filepath.Dir(clean)
	prefix := clean + string(filepath.Separator)
	c.mu.Lock()
	c.removeFileLocked(clean)
	c.removePrefixLocked(prefix)
	delete(c.dirs, clean)
	if parent != "" {
		delete(c.dirs, parent)
	}
	clear(c.trees)
	c.mu.Unlock()
}

func (c *WorkspaceCache) removePrefixLocked(prefix string) {
	for k := range c.files {
		if strings.HasPrefix(k, prefix) {
			c.removeFileLocked(k)
		}
	}
	for k := range c.dirs {
		if strings.HasPrefix(k, prefix) {
			delete(c.dirs, k)
		}
	}
}

func (c *WorkspaceCache) RefreshAll(root string, warm bool) {
	c.mu.Lock()
	c.lru.Init()
	clear(c.files)
	clear(c.dirs)
	clear(c.trees)
	c.usedBytes.Store(c.remoteBytesLocked())
	c.indexedFiles = 0
	clear(c.localRootStats)
	c.manualRefreshes.Add(1)
	c.mu.Unlock()

	if warm && root != "" {
		c.warmWorkspace(filepath.Clean(root))
	}
}

func (c *WorkspaceCache) warmWorkspace(root string) {
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return
	}
	var allFiles []string
	var warmList []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (SkipDirs[name] || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		allFiles = append(allFiles, p)
		if !strings.HasPrefix(name, ".") && len(warmList) < maxWarmFiles {
			warmList = append(warmList, p)
		}
		if len(allFiles) >= maxTreeFiles {
			return filepath.SkipAll
		}
		return nil
	})

	c.mu.Lock()
	c.trees[root] = treeEntry{stamp: extractFileStamp(st), files: allFiles}
	c.indexedFiles = len(allFiles)
	c.lastIndexedAt = time.Now()
	c.localRootStats[root] = &rootIndexState{files: len(allFiles), status: "watching", indexedAt: c.lastIndexedAt}
	warmBudget := c.capBytes / 2
	c.mu.Unlock()

	var warmed int64
	for _, f := range warmList {
		if warmBudget > 0 && warmed >= warmBudget {
			break
		}
		if snap, _, err := c.GetFile(f, false, 512*1024); err == nil {
			warmed += snap.Size
		}
	}
}

func (c *WorkspaceCache) SweepStale() int {
	c.mu.RLock()
	empty := len(c.files) == 0 && len(c.dirs) == 0 && len(c.trees) == 0
	c.mu.RUnlock()
	if empty {
		return 0
	}
	fKeys, fMeta, dMeta, tMeta := c.snapshotMeta()
	staleFiles := findStaleFiles(fKeys, fMeta)
	staleDirs := findStaleDirs(dMeta)
	staleTrees := findStaleDirs(tMeta)
	if len(staleFiles) == 0 && len(staleDirs) == 0 && len(staleTrees) == 0 {
		return 0
	}
	return c.evictStale(staleFiles, staleDirs, staleTrees)
}

func (c *WorkspaceCache) snapshotMeta() ([]string, map[string]fileStamp, map[string]fileStamp, map[string]fileStamp) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	fKeys := make([]string, 0, len(c.files))
	fMeta := make(map[string]fileStamp, len(c.files))
	for k, el := range c.files {
		n := el.Value.(*fileNode)
		fKeys = append(fKeys, k)
		fMeta[k] = n.snap.stamp
	}
	dMeta := make(map[string]fileStamp, len(c.dirs))
	for k, v := range c.dirs {
		dMeta[k] = v.stamp
	}
	tMeta := make(map[string]fileStamp, len(c.trees))
	for k, v := range c.trees {
		tMeta[k] = v.stamp
	}
	return fKeys, fMeta, dMeta, tMeta
}

func (c *WorkspaceCache) evictStale(staleFiles, staleDirs, staleTrees []string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := 0
	for _, p := range staleFiles {
		if c.removeFileLocked(p) {
			changed++
		}
	}
	for _, p := range staleDirs {
		if _, ok := c.dirs[p]; ok {
			delete(c.dirs, p)
			changed++
		}
	}
	for _, r := range staleTrees {
		if _, ok := c.trees[r]; ok {
			delete(c.trees, r)
			changed++
		}
	}
	if len(staleFiles) > 0 {
		clear(c.trees)
	}
	c.autoInvalidations.Add(int64(changed))
	return changed
}

func (c *WorkspaceCache) Stats() Metrics {
	c.mu.RLock()
	defer c.mu.RUnlock()
	hits := c.hits.Load()
	misses := c.misses.Load()
	total := hits + misses
	rate := 0
	if total > 0 {
		rate = int((hits * 100) / total)
	}
	var avgHit, avgMiss int64
	if hits > 0 {
		avgHit = (c.hitNsTotal.Load() / hits) / 1000
	}
	if misses > 0 {
		avgMiss = (c.missNsTotal.Load() / misses) / 1000
	}
	lastIdx := ""
	if !c.lastIndexedAt.IsZero() {
		lastIdx = c.lastIndexedAt.Format("15:04:05")
	}
	return Metrics{
		FilesCached:       len(c.files),
		DirsCached:        len(c.dirs),
		TreeRoots:         len(c.trees),
		IndexedFiles:      c.indexedFiles,
		WatchRoot:         c.watchRoot,
		WatchedDirs:       c.watchedDirs,
		WatchTruncated:    c.watchTruncated,
		LastIndexedAt:     lastIdx,
		BytesUsed:         c.usedBytes.Load(),
		BytesCap:          c.capBytes,
		Hits:              hits,
		Misses:            misses,
		HitRatePct:        rate,
		Evictions:         c.evictions.Load(),
		AutoInvalidations: c.autoInvalidations.Load(),
		StaleBypassed:     c.staleBypassed.Load(),
		ManualRefreshes:   c.manualRefreshes.Load(),
		AvgHitUs:          avgHit,
		AvgMissUs:         avgMiss,
		WatcherActive:     c.watcher != nil,
		HotFiles:          c.topHotLocked(8),
		Targets:           c.targetMetricsLocked(),
	}
}

func (c *WorkspaceCache) topHotLocked(limit int) []HotFile {
	if limit <= 0 || len(c.files) == 0 {
		return []HotFile{}
	}
	out := make([]HotFile, 0, min(limit, len(c.files)))
	prefixLen := len(c.watchRoot)
	for _, el := range c.files {
		n := el.Value.(*fileNode)
		hits := n.hits.Load()
		if len(out) == limit && hits <= out[limit-1].Hits {
			continue
		}
		item := HotFile{Path: hotRelPath(n.key, c.watchRoot, prefixLen), Hits: hits, Bytes: n.snap.Size}
		out = insertTopHot(out, item, limit)
	}
	return out
}

func hotRelPath(full, watchRoot string, prefixLen int) string {
	rel := full
	if prefixLen > 0 && len(rel) > prefixLen && rel[prefixLen] == filepath.Separator && strings.HasPrefix(rel, watchRoot) {
		rel = rel[prefixLen+1:]
	} else {
		rel = filepath.Base(rel)
	}
	if filepath.Separator == '/' {
		return rel
	}
	return filepath.ToSlash(rel)
}

func insertTopHot(out []HotFile, item HotFile, limit int) []HotFile {
	if len(out) < limit {
		out = append(out, item)
	} else {
		out[limit-1] = item
	}
	for i := len(out) - 1; i > 0 && out[i].Hits > out[i-1].Hits; i-- {
		out[i], out[i-1] = out[i-1], out[i]
	}
	return out
}

func (c *WorkspaceCache) removeFileLocked(path string) bool {
	el, ok := c.files[path]
	if !ok {
		return false
	}
	n := el.Value.(*fileNode)
	c.lru.Remove(el)
	delete(c.files, path)
	c.usedBytes.Add(-n.snap.Size)
	return true
}

func addWatchSubtree(w *fsnotify.Watcher, root string, existing int) (int, bool) {
	count := existing
	truncated := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p != root && (SkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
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

func (c *WorkspaceCache) flushPendingWatch(w *fsnotify.Watcher, pending map[string]struct{}) {
	if len(pending) == 0 {
		return
	}
	n := len(pending)
	c.mu.RLock()
	curDirs := c.watchedDirs
	wasTrunc := c.watchTruncated
	c.mu.RUnlock()
	for p := range pending {
		c.InvalidatePath(p)
		if st, err := os.Stat(p); err == nil && st.IsDir() && !SkipDirs[filepath.Base(p)] && !strings.HasPrefix(filepath.Base(p), ".") {
			var trunc bool
			curDirs, trunc = addWatchSubtree(w, p, curDirs)
			wasTrunc = wasTrunc || trunc
		}
	}
	clear(pending)
	c.mu.Lock()
	c.watchedDirs = curDirs
	c.watchTruncated = wasTrunc
	c.autoInvalidations.Add(int64(n))
	c.mu.Unlock()
	if c.onAutoRefresh != nil {
		c.onAutoRefresh(n)
	}
}

func (c *WorkspaceCache) watchLoop(w *fsnotify.Watcher, stopCh <-chan struct{}) {
	sweep := time.NewTicker(sweepInterval)
	defer sweep.Stop()
	var timer *time.Timer
	pending := make(map[string]struct{})
	var timerCh <-chan time.Time

	for {
		select {
		case <-stopCh:
			stopTimer(timer)
			return
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			pending[ev.Name] = struct{}{}
			timer, timerCh = resetDebounce(timer)
		case <-timerCh:
			timer, timerCh = nil, nil
			c.flushPendingWatch(w, pending)
		case <-sweep.C:
			if n := c.SweepStale(); n > 0 && c.onAutoRefresh != nil {
				c.onAutoRefresh(n)
			}
		case <-w.Errors:
		}
	}
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

func resetDebounce(t *time.Timer) (*time.Timer, <-chan time.Time) {
	if t == nil {
		t = time.NewTimer(debounceInterval)
	} else {
		t.Reset(debounceInterval)
	}
	return t, t.C
}

func buildFileSnapshot(raw []byte, stamp fileStamp) FileSnapshot {
	bin := isBinaryBytes(raw)
	sum := sha256.Sum256(raw)
	var lines []string
	if !bin {
		lines = splitLines(string(raw))
	}
	return FileSnapshot{
		Raw:      raw,
		IsBinary: bin,
		Lines:    lines,
		Size:     int64(len(raw)),
		MtimeNs:  stamp.MtimeNs,
		SHA256:   hex.EncodeToString(sum[:]),
		stamp:    stamp,
	}
}

func findStaleFiles(keys []string, meta map[string]fileStamp) []string {
	var stale []string
	for _, k := range keys {
		want := meta[k]
		got, _, err := statFileStamp(k)
		if err != nil || got != want {
			stale = append(stale, k)
		}
	}
	return stale
}

func findStaleDirs(meta map[string]fileStamp) []string {
	var stale []string
	for k, want := range meta {
		got, _, err := statFileStamp(k)
		if err != nil || got != want {
			stale = append(stale, k)
		}
	}
	return stale
}

func isBinaryBytes(b []byte) bool {
	if len(b) > 8192 {
		b = b[:8192]
	}
	return bytes.IndexByte(b, 0) >= 0
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}
