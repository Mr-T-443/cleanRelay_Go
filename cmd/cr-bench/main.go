// Command cr-bench is a self-contained end-to-end stress tester and profiler for cleanRelay_Go.
// It boots an isolated cleanrelay server, drives concurrent MCP + WebUI + Live Guidance traffic,
// and reports throughput, p50/p95/p99 latencies, RSS/heap memory, and goroutine leak deltas.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cleanrelay/internal/auth"
	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
	"cleanrelay/internal/execx"
	"cleanrelay/internal/fsops"
	"cleanrelay/internal/gate"
	"cleanrelay/internal/history"
	"cleanrelay/internal/inbox"
	"cleanrelay/internal/mcpserver"
	"cleanrelay/internal/safety"
	"cleanrelay/internal/security"
	"cleanrelay/internal/sysinfo"
	"cleanrelay/internal/telemetry"
	"cleanrelay/internal/tunnel"
	"cleanrelay/internal/webui"
)

type benchSuite struct {
	server     *httptest.Server
	client     *http.Client
	token      string
	admin      string
	inboxQueue *inbox.Queue
	histStore  *history.Store
	verMu      sync.RWMutex
	cachedVer  string
	cleanup    func()
}

type scenarioResult struct {
	Name      string
	Requests  int64
	Errors    int64
	Elapsed   time.Duration
	ReqPerSec float64
	P50Us     int64
	P95Us     int64
	P99Us     int64
}

func main() {
	workers := flag.Int("workers", 8, "concurrent HTTP workers per scenario")
	duration := flag.Duration("duration", 1500*time.Millisecond, "duration per stress scenario")
	withHistory := flag.Bool("history", true, "enable JSONL history recording during stress test")
	cpuProf := flag.String("cpuprofile", "", "write CPU pprof profile to file")
	memProf := flag.String("memprofile", "", "write heap pprof profile to file")
	flag.Parse()

	if *cpuProf != "" {
		f, err := os.Create(*cpuProf)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cpuprofile: %v\n", err)
			os.Exit(1)
		}
		_ = pprof.StartCPUProfile(f)
		defer func() {
			pprof.StopCPUProfile()
			_ = f.Close()
		}()
	}

	suite, err := bootIsolatedSuite(*withHistory)
	if err != nil {
		fmt.Fprintf(os.Stderr, "boot suite failed: %v\n", err)
		os.Exit(1)
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	goroutinesBefore := runtime.NumGoroutine()

	fmt.Printf("cleanRelay_Go End-to-End Stress Benchmark (workers=%d, duration=%s, history=%v)\n",
		*workers, *duration, *withHistory)
	fmt.Println(strings.Repeat("-", 92))
	fmt.Printf("%-26s %9s %7s %10s %9s %9s %9s\n", "SCENARIO", "REQS", "ERRS", "REQ/S", "P50(us)", "P95(us)", "P99(us)")
	fmt.Println(strings.Repeat("-", 92))

	scenarios := []struct {
		name string
		fn   func(*http.Client) error
	}{
		{"mcp_read_cached", suite.callMCPRead},
		{"mcp_batch_read_4x", suite.callMCPBatchRead},
		{"mcp_search_literal", suite.callMCPSearch},
		{"mcp_manage_status", suite.callMCPStatus},
		{"mcp_write_ack", suite.callMCPWrite},
		{"mcp_live_guidance_loop", suite.callLiveGuidanceRoundtrip},
		{"webui_api_health", suite.callWebUIHealth},
		{"webui_api_state", suite.callWebUIState},
		{"webui_api_state_304", suite.callWebUIState304},
		{"webui_api_logs_filter", suite.callWebUILogs},
		{"webui_api_history_fts", suite.callWebUIHistorySearch},
	}

	var totalErrs int64
	for _, sc := range scenarios {
		res := runScenario(sc.name, *workers, *duration, suite.client, sc.fn)
		totalErrs += res.Errors
		fmt.Printf("%-26s %9d %7d %10.1f %9d %9d %9d\n",
			res.Name, res.Requests, res.Errors, res.ReqPerSec, res.P50Us, res.P95Us, res.P99Us)
	}

	if suite.histStore != nil {
		hs := suite.histStore.Stats()
		fmt.Printf("History JSONL: entries=%d sessions=%d segments=%d size=%.1f KB\n",
			hs.TotalEntries, hs.TotalSessions, hs.SegmentFiles, float64(hs.DBBytes)/1024)
	}
	if *memProf != "" {
		if f, err := os.Create(*memProf); err == nil {
			_ = pprof.WriteHeapProfile(f)
			_ = f.Close()
		}
	}
	suite.cleanup()
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	goroutinesAfter := runtime.NumGoroutine()

	fmt.Println(strings.Repeat("-", 92))
	fmt.Printf("Heap: before=%.2f MB -> after=%.2f MB | Goroutines: before=%d -> after=%d (delta=%+d)\n",
		float64(memBefore.HeapAlloc)/(1024*1024),
		float64(memAfter.HeapAlloc)/(1024*1024),
		goroutinesBefore, goroutinesAfter, goroutinesAfter-goroutinesBefore)
	if totalErrs > 0 {
		os.Exit(1)
	}
}

func bootIsolatedSuite(withHistory bool) (*benchSuite, error) {
	home, err := os.MkdirTemp("", "cr-bench-home-*")
	if err != nil {
		return nil, err
	}
	proj, err := os.MkdirTemp("", "cr-bench-proj-*")
	if err != nil {
		_ = os.RemoveAll(home)
		return nil, err
	}
	_ = os.WriteFile(filepath.Join(proj, "sample.go"), []byte(strings.Repeat("package main\nfunc main() { println(\"hello\") }\n", 20)), 0o600)
	_ = os.WriteFile(filepath.Join(proj, "notes.md"), []byte("# Notes\nKeep it simple and fast.\n"), 0o600)

	st, err := config.Load(config.LoadOptions{DataDir: home, ProjectDir: proj, TokenOverride: "bench-secret-token"})
	if err != nil {
		return nil, err
	}
	red := security.NewRedactor(st.Secrets()...)
	hub, _ := telemetry.NewHub("error", false, true, "")
	hub.SetRedactor(red.Scrub)
	wsCache := cache.New(16, nil)
	fsSvc := fsops.NewService(st, wsCache)
	execMgr := execx.NewManager(nil)
	gateMgr := gate.NewManager(hub)
	authMgr := auth.NewManager(home, st.Token(), nil)
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	tunMgr := tunnel.NewManager(home, 9494, "", "", nil)

	var hist *history.Store
	if withHistory {
		hist, err = history.Open(home, st.Get().History, red.Scrub)
		if err != nil {
			return nil, err
		}
	}
	q := inbox.New(nil, red.Scrub)

	mcpSrv := mcpserver.New(st, hub, wsCache, fsSvc, execMgr, gateMgr, authMgr, eval, sysCol)
	mcpSrv.SetRedactor(red)
	mcpSrv.SetHistory(hist)
	mcpSrv.SetInbox(q)

	uiSrv := webui.NewServer(9494, st, hub, wsCache, gateMgr, execMgr, tunMgr, authMgr, mcpSrv, eval, sysCol)
	uiSrv.SetRedactor(red)
	uiSrv.SetHistory(hist)
	uiSrv.SetInbox(q)

	ts := httptest.NewServer(uiSrv.Handler())
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 128,
			IdleConnTimeout:     30 * time.Second,
		},
	}
	return &benchSuite{
		server:     ts,
		client:     client,
		token:      st.Token(),
		admin:      authMgr.AdminSecret(),
		inboxQueue: q,
		histStore:  hist,
		cleanup: func() {
			ts.Close()
			client.CloseIdleConnections()
			execMgr.StopAll()
			if hist != nil {
				_ = hist.Close()
			}
			hub.Close()
			_ = os.RemoveAll(home)
			_ = os.RemoveAll(proj)
		},
	}, nil
}

func runScenario(name string, workers int, dur time.Duration, client *http.Client, fn func(*http.Client) error) scenarioResult {
	ctx, cancel := context.WithTimeout(context.Background(), dur)
	defer cancel()

	var reqs, errs atomic.Int64
	latPerWorker := make([][]int64, workers)
	t0 := time.Now()

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			local := make([]int64, 0, 1024)
			for ctx.Err() == nil {
				st := time.Now()
				err := fn(client)
				local = append(local, time.Since(st).Microseconds())
				reqs.Add(1)
				if err != nil {
					errs.Add(1)
				}
			}
			latPerWorker[idx] = local
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(t0)

	all := make([]int64, 0, int(reqs.Load()))
	for _, s := range latPerWorker {
		all = append(all, s...)
	}
	slices.Sort(all)
	total := reqs.Load()
	return scenarioResult{
		Name:      name,
		Requests:  total,
		Errors:    errs.Load(),
		Elapsed:   elapsed,
		ReqPerSec: float64(total) / elapsed.Seconds(),
		P50Us:     percentile(all, 50),
		P95Us:     percentile(all, 95),
		P99Us:     percentile(all, 99),
	}
}

func percentile(sorted []int64, pct int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := (len(sorted)*pct + 99) / 100 - 1
	return sorted[max(0, min(idx, len(sorted)-1))]
}

var (
	payloadRead   = []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"path":"sample.go"}}}`)
	payloadBatch  = []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read","arguments":{"paths":["sample.go","notes.md","sample.go","notes.md"]}}}`)
	payloadSearch = []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search","arguments":{"query":"hello"}}}`)
	payloadStat   = []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"manage","arguments":{"op":"status"}}}`)
	payloadWrite  = []byte(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"write","arguments":{"path":"scratch.txt","content":"bench line 1\nbench line 2\n"}}}`)
)

func (b *benchSuite) postMCP(client *http.Client, payload []byte) error {
	req, err := http.NewRequest(http.MethodPost, b.server.URL+"/mcp/"+b.token, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Host = "127.0.0.1:9494"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func (b *benchSuite) callMCPRead(c *http.Client) error      { return b.postMCP(c, payloadRead) }
func (b *benchSuite) callMCPBatchRead(c *http.Client) error { return b.postMCP(c, payloadBatch) }
func (b *benchSuite) callMCPSearch(c *http.Client) error    { return b.postMCP(c, payloadSearch) }
func (b *benchSuite) callMCPStatus(c *http.Client) error    { return b.postMCP(c, payloadStat) }
func (b *benchSuite) callMCPWrite(c *http.Client) error     { return b.postMCP(c, payloadWrite) }

func (b *benchSuite) callLiveGuidanceRoundtrip(c *http.Client) error {
	body, _ := json.Marshal(map[string]string{"text": "keep checking edge cases", "category": "instruction", "priority": "normal"})
	req, err := http.NewRequest(http.MethodPost, b.server.URL+"/api/inbox", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Host = "127.0.0.1:9494"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Web2Pc-Admin", b.admin)
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("inbox enqueue status %d", resp.StatusCode)
	}
	return b.postMCP(c, payloadStat)
}

func (b *benchSuite) getAdminAPI(c *http.Client, path string) error {
	req, err := http.NewRequest(http.MethodGet, b.server.URL+path, nil)
	if err != nil {
		return err
	}
	req.Host = "127.0.0.1:9494"
	req.Header.Set("X-Web2Pc-Admin", b.admin)
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s status %d", path, resp.StatusCode)
	}
	return nil
}

func (b *benchSuite) callWebUIHealth(c *http.Client) error { return b.getAdminAPI(c, "/api/health") }
func (b *benchSuite) callWebUIState(c *http.Client) error  { return b.getAdminAPI(c, "/api/state") }
func (b *benchSuite) callWebUIState304(c *http.Client) error {
	ver := b.fetchStateVer(c)
	req, err := http.NewRequest(http.MethodGet, b.server.URL+"/api/state?since_ver="+ver, nil)
	if err != nil {
		return err
	}
	req.Host = "127.0.0.1:9494"
	req.Header.Set("X-Web2Pc-Admin", b.admin)
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/api/state?since_ver status %d", resp.StatusCode)
	}
	return nil
}

func (b *benchSuite) fetchStateVer(c *http.Client) string {
	b.verMu.RLock()
	v := b.cachedVer
	b.verMu.RUnlock()
	if v != "" {
		return v
	}
	req, err := http.NewRequest(http.MethodGet, b.server.URL+"/api/state", nil)
	if err != nil {
		return ""
	}
	req.Host = "127.0.0.1:9494"
	req.Header.Set("X-Web2Pc-Admin", b.admin)
	resp, err := c.Do(req)
	if err != nil {
		return ""
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	v = resp.Header.Get("X-State-Ver")
	b.verMu.Lock()
	b.cachedVer = v
	b.verMu.Unlock()
	return v
}
func (b *benchSuite) callWebUILogs(c *http.Client) error {
	return b.getAdminAPI(c, "/api/logs?level=all&limit=50")
}
func (b *benchSuite) callWebUIHistorySearch(c *http.Client) error {
	return b.getAdminAPI(c, "/api/history/search?q=hello&tool=read&limit=25")
}
