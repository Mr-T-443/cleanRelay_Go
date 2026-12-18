package fsops

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cleanrelay/internal/config"
)

func newTestFS(t *testing.T) *Service {
	t.Helper()
	t.Setenv("WEB2PC_HOME", t.TempDir())
	jail := true
	st, err := config.Load(config.LoadOptions{
		ProjectDir:    t.TempDir(),
		TokenOverride: "tok",
		FolderJail:    &jail,
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewService(st)
}

func TestReadAfterExternalWrite(t *testing.T) {
	svc := newTestFS(t)
	ctx := context.Background()

	content := "alpha\nbeta\ngamma\n"
	if _, err := svc.Write(WriteParams{Path: "src/app.txt", Content: &content}); err != nil {
		t.Fatal(err)
	}
	out1, err := svc.Read(ctx, ReadParams{Path: "src/app.txt", Start: 2, End: 3})
	if err != nil || !strings.Contains(out1, "beta") || strings.Contains(out1, "alpha") {
		t.Fatalf("read1 out=%q err=%v", out1, err)
	}
	if err := os.WriteFile(filepath.Join(svc.store.ProjectRoot(), "src/app.txt"), []byte("alpha\nBETA\ngamma\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := svc.Read(ctx, ReadParams{Path: "src/app.txt"}); err != nil || !strings.Contains(out, "BETA") {
		t.Fatalf("external edit missing: %q %v", out, err)
	}
}

func TestEditSearchAndManage(t *testing.T) {
	svc := newTestFS(t)
	ctx := context.Background()
	content := "alpha\nbeta\ngamma\n"
	_, _ = svc.Write(WriteParams{Path: "src/app.txt", Content: &content})

	rep := "BETA"
	if dryOut, err := svc.Write(WriteParams{Path: "src/app.txt", Old: "beta", New: &rep, DryRun: true}); err != nil || !strings.Contains(dryOut, "+BETA") {
		t.Fatalf("dry_run failed: %q err=%v", dryOut, err)
	}
	if _, err := svc.Write(WriteParams{Path: "src/app.txt", Old: "beta", New: &rep}); err != nil {
		t.Fatal(err)
	}
	if sOut, err := svc.Search(ctx, SearchParams{Query: "BETA"}); err != nil || !strings.Contains(sOut, "src/app.txt:2: BETA") {
		t.Fatalf("search got %q err=%v", sOut, err)
	}
	if _, err := svc.Manage(ctx, ManageParams{Op: "rm", Path: ".", Recursive: true}); err == nil {
		t.Fatal("expected error deleting root")
	}
	if _, err := svc.Manage(ctx, ManageParams{Op: "rm", Path: "src", Recursive: true}); err != nil {
		t.Fatalf("rm src failed: %v", err)
	}
}

func TestSSRFIPBlocking(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1"} {
		if !IsBlockedIP(netip.MustParseAddr(s)) {
			t.Fatalf("expected %s blocked", s)
		}
	}
	if IsBlockedIP(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("1.1.1.1 should be allowed")
	}
	svc := newTestFS(t)
	if _, err := svc.FetchURL(context.Background(), "http://example.com"); err == nil {
		t.Fatal("expected http:// rejected")
	}
}

func TestManageMutatingGit(t *testing.T) {
	svc := &Service{}
	if svc.ManageMutating("git", "status", "--short") {
		t.Fatal("git status must be read-only")
	}
	if svc.ManageMutating("git", "branch", "-a") {
		t.Fatal("git branch -a must be read-only")
	}
	if !svc.ManageMutating("git", "branch", "-D", "tmp") {
		t.Fatal("git branch -D must be mutating")
	}
	if !svc.ManageMutating("git", "commit", "-m", "hi") {
		t.Fatal("git commit must be mutating")
	}
}

func TestDirectReadLimits(t *testing.T) {
	for _, tc := range []struct {
		input string
		ok    bool
	}{{"", true}, {"abcd", true}, {"abcde", false}} {
		data, err := readContents(strings.NewReader(tc.input), 4)
		if (err == nil) != tc.ok || tc.ok && string(data) != tc.input {
			t.Fatalf("limit for %q: %v %q", tc.input, err, data)
		}
	}
}

func TestFreshDirectoryAndSearch(t *testing.T) {
	svc := newTestFS(t)
	ctx := context.Background()
	name := "live.txt"
	path := filepath.Join(svc.store.ProjectRoot(), name)
	for _, exists := range []bool{false, true, false} {
		listing, err := svc.Read(ctx, ReadParams{Path: "."})
		if err != nil || strings.Contains(listing, name) != exists {
			t.Fatalf("listing: %v %q", err, listing)
		}
		found, err := svc.Search(ctx, SearchParams{Query: "needle"})
		if err != nil || strings.Contains(found, name) != exists {
			t.Fatalf("search: %v %q", err, found)
		}
		if exists {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, []byte("needle\r\n"), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestBinaryAndCRLF(t *testing.T) {
	svc := newTestFS(t)
	path := filepath.Join(svc.store.ProjectRoot(), "sample")
	if err := os.WriteFile(path, []byte("first\r\nsecond\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Read(context.Background(), ReadParams{Path: "sample", Start: 2, End: 2})
	if err != nil || !strings.Contains(got, "second") || strings.ContainsAny(got, "\r") {
		t.Fatalf("%q: %v", got, err)
	}
	if err := os.WriteFile(path, []byte("x\x00y"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Read(context.Background(), ReadParams{Path: "sample"}); err == nil {
		t.Fatal("expected binary error")
	}
}
