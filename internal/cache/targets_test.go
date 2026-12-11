package cache

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRemoteTargetCacheIsolationAndTTL(t *testing.T) {
	c := New(4, nil)
	c.ConfigureRemoteTargets([]RemoteTargetConfig{
		{Target: "router1", Enabled: true, TTLSec: 60},
		{Target: "router2", Enabled: true, TTLSec: 60},
	})

	c.PutRemote("router1", "/etc/config/network", "config interface lan", time.Minute)
	c.PutRemote("router2", "/etc/config/network", "config interface wan", time.Minute)

	v1, ok1 := c.GetRemote("router1", "/etc/config/network", false)
	v2, ok2 := c.GetRemote("router2", "/etc/config/network", false)
	if !ok1 || v1 != "config interface lan" {
		t.Fatalf("router1 cache miss or wrong value: %q (%v)", v1, ok1)
	}
	if !ok2 || v2 != "config interface wan" {
		t.Fatalf("router2 cache miss or wrong value: %q (%v)", v2, ok2)
	}

	c.InvalidateTarget("router1")
	if _, ok := c.GetRemote("router1", "/etc/config/network", false); ok {
		t.Fatalf("expected router1 cache invalidated")
	}
	if v2After, ok := c.GetRemote("router2", "/etc/config/network", false); !ok || v2After != "config interface wan" {
		t.Fatalf("router2 should remain isolated after router1 invalidation")
	}

	// Verify TTL expiration
	c.PutRemote("router1", "/tmp/short", "temp", 5*time.Millisecond)
	time.Sleep(15 * time.Millisecond)
	if _, ok := c.GetRemote("router1", "/tmp/short", false); ok {
		t.Fatalf("expected short-TTL entry to expire")
	}
}

func TestMultiRootLocalRefreshAndExcludeGlobs(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	_ = os.WriteFile(filepath.Join(dirA, "keep.go"), []byte("package a\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dirA, "ignore.tmp"), []byte("junk\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dirB, "main.go"), []byte("package b\n"), 0o600)

	c := New(4, nil)
	roots := []WatchRoot{
		{Path: dirA, Enabled: true, Watch: true, ExcludeGlobs: []string{"*.tmp"}},
		{Path: dirB, Enabled: true, Watch: true},
	}
	if err := c.StartWatcherRoots(roots); err != nil {
		t.Fatalf("StartWatcherRoots: %v", err)
	}
	defer c.StopWatcher()
	c.RefreshLocalRoots(roots, true)

	stats := c.Stats()
	if len(stats.Targets) == 0 || stats.Targets[0].Target != "local" {
		t.Fatalf("expected local target metrics, got %+v", stats.Targets)
	}
	if len(stats.Targets[0].Roots) != 2 {
		t.Fatalf("expected 2 local roots, got %d", len(stats.Targets[0].Roots))
	}
	if stats.IndexedFiles != 2 {
		t.Fatalf("expected 2 indexed files (excluding *.tmp), got %d (roots=%+v)", stats.IndexedFiles, stats.Targets[0].Roots)
	}
}

func TestRefreshAllPopulatesSingleRootFileCount(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "b.go"), []byte("package b\n"), 0o600)

	c := New(4, nil)
	if err := c.StartWatcher(dir); err != nil {
		t.Fatalf("StartWatcher: %v", err)
	}
	defer c.StopWatcher()
	c.RefreshAll(dir, true)

	stats := c.Stats()
	if len(stats.Targets) == 0 || len(stats.Targets[0].Roots) != 1 {
		t.Fatalf("expected 1 local root, got %+v", stats.Targets)
	}
	if stats.IndexedFiles != 2 || stats.Targets[0].Roots[0].Files != 2 {
		t.Fatalf("expected root files=2 and indexed=2, got indexed=%d root=%+v", stats.IndexedFiles, stats.Targets[0].Roots[0])
	}
}

func BenchmarkCacheRemoteHit(b *testing.B) {
	c := New(8, nil)
	c.ConfigureRemoteTargets([]RemoteTargetConfig{{Target: "openwrt", Enabled: true, TTLSec: 300}})
	c.PutRemote("openwrt", "read:/etc/config/network", "config interface 'lan'\n\toption proto 'static'\n", 5*time.Minute)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, ok := c.GetRemote("openwrt", "read:/etc/config/network", false); !ok {
			b.Fatal("expected remote cache hit")
		}
	}
}
