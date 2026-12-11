package cache

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestLRUAndMtimeInvalidation(t *testing.T) {
	dir := t.TempDir()
	c := New(1, nil) // 1 MB cap
	f := filepath.Join(dir, "data.txt")
	if err := os.WriteFile(f, []byte("v1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	assertCacheFile(t, c, f, false, 2, "v1\nline2\n")
	assertCacheFile(t, c, f, true, 2, "v1\nline2\n")

	// Modify file externally -> mtime/size changes must bypass stale entry automatically
	time.Sleep(5 * time.Millisecond)
	if err := os.WriteFile(f, []byte("v2-updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertCacheFile(t, c, f, false, 1, "v2-updated\n")
}

func assertCacheFile(t *testing.T, c *WorkspaceCache, f string, wantHit bool, wantLines int, wantRaw string) {
	t.Helper()
	snap, hit, err := c.GetFile(f, false, 1024*1024)
	if err != nil || hit != wantHit || len(snap.Lines) != wantLines || string(snap.Raw) != wantRaw {
		t.Fatalf("GetFile hit=%v (want %v) lines=%d raw=%q err=%v", hit, wantHit, len(snap.Lines), string(snap.Raw), err)
	}
}

func TestWatcherAndConcurrentStress(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	autoCount := 0
	c := New(2, func(n int) {
		mu.Lock()
		autoCount += n
		mu.Unlock()
	})
	if err := c.StartWatcher(dir); err != nil {
		t.Fatal(err)
	}
	defer c.StopWatcher()

	f := filepath.Join(dir, "watch.txt")
	_ = os.WriteFile(f, []byte("alpha"), 0o644)
	_, _, _ = c.GetFile(f, false, 1024*1024)

	time.Sleep(40 * time.Millisecond)
	_ = os.WriteFile(f, []byte("beta-updated"), 0o644)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := autoCount
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p := filepath.Join(dir, fmt.Sprintf("f-%d.txt", id%6))
			_ = os.WriteFile(p, []byte("payload"), 0o644)
			_, _, _ = c.GetFile(p, false, 1024*1024)
			c.InvalidatePath(p)
		}(i)
	}
	wg.Wait()
	if c.Stats().Hits+c.Stats().Misses == 0 {
		t.Fatal("expected recorded cache hits/misses")
	}
}

func TestInodeReplacementInvalidatesCache(t *testing.T) {
	dir := t.TempDir()
	c := New(1, nil)
	f := filepath.Join(dir, "same_len.txt")
	if err := os.WriteFile(f, []byte("aaaa\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(f, ts, ts)

	assertCacheFile(t, c, f, false, 1, "aaaa\n")
	assertCacheFile(t, c, f, true, 1, "aaaa\n")

	tmp := filepath.Join(dir, ".tmp-replace")
	if err := os.WriteFile(tmp, []byte("bbbb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(tmp, ts, ts)
	if err := os.Rename(tmp, f); err != nil {
		t.Fatal(err)
	}
	assertCacheFile(t, c, f, false, 1, "bbbb\n")
}

func TestPeekRawHeadroom(t *testing.T) {
	dir := t.TempDir()
	cSmall := New(1, nil)
	cSmall.capBytes = 1024
	hot := filepath.Join(dir, "hot.txt")
	_ = os.WriteFile(hot, make([]byte, 800), 0o644)
	_, _, _ = cSmall.GetFile(hot, false, 1024*1024)
	other := filepath.Join(dir, "cold.txt")
	_ = os.WriteFile(other, []byte("cold-content\n"), 0o644)
	before := cSmall.Stats().FilesCached
	raw, _, isBin, hit, err := cSmall.PeekRaw(other, false, 1024*1024)
	if err != nil || isBin || hit || string(raw) != "cold-content\n" {
		t.Fatalf("PeekRaw unexpected: raw=%q bin=%v hit=%v err=%v", string(raw), isBin, hit, err)
	}
	if cSmall.Stats().FilesCached != before || cSmall.Stats().Evictions != 0 {
		t.Fatalf("PeekRaw evicted hot entry: before=%d after=%d evictions=%d", before, cSmall.Stats().FilesCached, cSmall.Stats().Evictions)
	}
}

func TestWarmWorkspaceIndex(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0o644)
	c := New(1, nil)
	if err := c.StartWatcher(dir); err != nil {
		t.Fatal(err)
	}
	defer c.StopWatcher()
	c.RefreshAll(dir, true)
	st := c.Stats()
	if st.IndexedFiles < 2 || !st.WatcherActive || st.WatchedDirs < 1 {
		t.Fatalf("expected warmed index and watcher, got %+v", st)
	}
}
