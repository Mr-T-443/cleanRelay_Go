package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"cleanrelay/internal/auth"
	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
	"cleanrelay/internal/fsops"
	"cleanrelay/internal/gate"
	"cleanrelay/internal/history"
	"cleanrelay/internal/inbox"
	"cleanrelay/internal/mcpserver"
	"cleanrelay/internal/netinfo"
	"cleanrelay/internal/safety"
	"cleanrelay/internal/security"
	"cleanrelay/internal/sysinfo"
	"cleanrelay/internal/telemetry"
	"cleanrelay/internal/termui"
	"cleanrelay/internal/tunnel"
	"cleanrelay/internal/webui"
)

type cliFlags struct {
	configPath             string
	dataDir                string
	port                   int
	randomPort             bool
	bind                   string
	lan                    bool
	hostname               string
	publicURL              string
	ipv4Only               bool
	ipv6Only               bool
	noTunnel               bool
	noQR                   bool
	qrURL                  string
	showVersion            bool
	dumpConfig             bool
	checkConfig            bool
	mode                   string
	jail                   bool
	allowSudo              bool
	cfToken                string
	cfBin                  string
	cacheMB                int
	maxConcurrency         int
	logLevel               string
	logJSON                bool
	logFile                string
	pprof                  bool
	token                  string
	rotateToken            bool
	stdio                  bool
	noOpen                 bool
	quiet                  bool
	systemInstructionsFile string
	systemInstructionsText string
	set                    map[string]bool
}

func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func parseFlags() (cliFlags, string) {
	var f cliFlags
	flag.StringVar(&f.configPath, "config", envFirst("CLEANRELAY_CONFIG", "WEB2PC_CONFIG"), "optional path to config.ini")
	flag.StringVar(&f.dataDir, "data-dir", envFirst("CLEANRELAY_DATA_DIR", "CLEANRELAY_HOME", "WEB2PC_HOME"), "data directory (default ~/.cleanrelay)")
	flag.IntVar(&f.port, "port", 0, "listen port (0 = pick random unused port)")
	flag.BoolVar(&f.randomPort, "random-port", false, "always pick a random unused port (overrides config.ini)")
	flag.StringVar(&f.bind, "bind", "", "explicit bind IP/host (default: dual-stack IPv4+IPv6)")
	flag.BoolVar(&f.lan, "lan", false, "expose WebUI on whole LAN over IPv4+IPv6 (tunnel still blocks WebUI)")
	flag.StringVar(&f.hostname, "hostname", "", "override auto-detected LAN hostname")
	flag.StringVar(&f.publicURL, "public-url", envFirst("CLEANRELAY_PUBLIC_URL", "WEB2PC_PUBLIC_URL"), "explicit public HTTPS base URL for Tailscale Funnel or reverse proxy")
	flag.BoolVar(&f.ipv4Only, "ipv4-only", false, "bind IPv4 only (default: IPv4+IPv6 dual-stack)")
	flag.BoolVar(&f.ipv6Only, "ipv6-only", false, "bind IPv6 only (default: IPv4+IPv6 dual-stack)")
	flag.BoolVar(&f.noTunnel, "no-tunnel", false, "disable Cloudflare tunnel (local/LAN only)")
	flag.BoolVar(&f.noQR, "no-qr", false, "do not print startup QR code box in terminal")
	flag.StringVar(&f.qrURL, "qr-url", "auto", "QR code target: auto, hostname, ipv4, ipv6, or local")
	flag.BoolVar(&f.showVersion, "version", false, "print cleanrelay version and exit")
	flag.BoolVar(&f.dumpConfig, "dump-config", false, "print effective active configuration as INI and exit")
	flag.BoolVar(&f.checkConfig, "check-config", false, "validate config.ini and exit")
	flag.StringVar(&f.mode, "mode", "", "execution mode: yolo (default), permission, or readonly")
	flag.BoolVar(&f.jail, "jail", false, "restrict file tools inside project folder")
	flag.BoolVar(&f.allowSudo, "allow-sudo", false, "explicit opt-in: allow non-interactive sudo execution")
	flag.StringVar(&f.cfToken, "cf-token", envFirst("CLEANRELAY_CF_TOKEN", "WEB2PC_CF_TOKEN"), "optional Cloudflare Named Tunnel token")
	flag.StringVar(&f.cfBin, "cf-bin", envFirst("CLEANRELAY_CF_BIN", "WEB2PC_CF_BIN"), "optional custom path to cloudflared binary")
	flag.IntVar(&f.cacheMB, "cache-mb", 0, "workspace cache memory cap in MB (default 64)")
	flag.IntVar(&f.maxConcurrency, "max-concurrency", 0, "max concurrent parallel tasks (default 8, range 1-64)")
	flag.StringVar(&f.logLevel, "log-level", "", "log level: trace, debug, info, warn, error")
	flag.BoolVar(&f.logJSON, "log-json", false, "emit JSON log lines")
	flag.StringVar(&f.logFile, "log-file", "", "optional log file path")
	flag.BoolVar(&f.pprof, "pprof", false, "enable local-only /debug/pprof/* endpoints (stealth 404 over tunnels)")
	flag.StringVar(&f.token, "token", envFirst("CLEANRELAY_TOKEN", "WEB2PC_TOKEN"), "override MCP bearer token")
	flag.BoolVar(&f.rotateToken, "rotate-token", false, "generate and persist a new MCP token")
	flag.BoolVar(&f.stdio, "stdio", false, "also serve MCP over stdin/stdout")
	flag.BoolVar(&f.noOpen, "no-open", false, "do not open dashboard in browser on startup")
	flag.BoolVar(&f.quiet, "quiet", false, "suppress stderr logs and startup banner")
	flag.StringVar(&f.systemInstructionsFile, "system-instructions-file", "", "optional system instructions file path")
	flag.StringVar(&f.systemInstructionsText, "system-instructions", "", "optional custom system instructions text")
	flag.Usage = printHelp
	flag.Parse()

	f.set = make(map[string]bool)
	flag.Visit(func(fl *flag.Flag) { f.set[fl.Name] = true })

	proj := flag.Arg(0)
	if proj == "" {
		proj = envFirst("CLEANRELAY_PROJECT", "WEB2PC_PROJECT")
	}
	return f, proj
}

func main() {
	f, proj := parseFlags()
	if handleEarlyCommands(f, proj) {
		return
	}
	store, err := loadStore(f, proj)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init config: %v\n", err)
		os.Exit(1)
	}
	if f.checkConfig {
		fmt.Fprintf(os.Stdout, "config OK (data_dir=%s project=%s)\n", store.HomeDir(), store.ProjectRoot())
		return
	}
	if f.dumpConfig {
		fmt.Print(store.DumpINI())
		return
	}
	applyINIRuntimeFlags(&f, store.INIRuntime())

	st := store.Get()
	hub, err := telemetry.NewHub(st.LogLevel, f.logJSON, f.quiet || f.stdio, f.logFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init logger: %v\n", err)
		os.Exit(1)
	}
	if st.LogMaxEntries > 0 {
		hub.SetMaxLogs(st.LogMaxEntries)
	}
	defer hub.Close()

	ln, actualPort, dual, err := netinfo.Listen(netinfo.ListenOptions{
		Port: f.port, Bind: f.bind, LAN: f.lan,
		IPv4Only: f.ipv4Only, IPv6Only: f.ipv6Only, RandomPort: f.randomPort,
	})
	if err != nil {
		hub.Log(telemetry.LevelError, "SYS", "listen failed: %v", err)
		os.Exit(1)
	}
	if runServer(f, store, hub, ln, actualPort, dual) {
		restartRelay(hub)
	}
}

func restartRelay(hub *telemetry.Hub) {
	if err := syscall.Exec("/proc/self/exe", os.Args, os.Environ()); err != nil {
		hub.Log(telemetry.LevelError, "SYS", "restart failed: %v", err)
		os.Exit(1)
	}
}

func supportsRestart(f cliFlags) bool {
	return runtime.GOOS == "linux" && !f.stdio && !f.rotateToken && !f.randomPort && f.port > 0
}

func handleEarlyCommands(f cliFlags, proj string) bool {
	if f.showVersion || proj == "version" {
		fmt.Printf("cleanrelay v%s (%s/%s)\n", mcpserver.ServerVersion, runtime.GOOS, runtime.GOARCH)
		return true
	}
	if proj == "help" {
		printHelp()
		return true
	}
	if proj == "conf" {
		if err := runConfCommand(f.configPath); err != nil {
			fmt.Fprintf(os.Stderr, "conf: %v\n", err)
			os.Exit(1)
		}
		return true
	}
	if proj == "doctor" {
		os.Exit(runDoctorCommand(f))
	}
	return false
}

func loadStore(f cliFlags, proj string) (*config.Store, error) {
	var jailPtr, sudoPtr *bool
	if f.jail {
		v := true
		jailPtr = &v
	}
	if f.allowSudo {
		v := true
		sudoPtr = &v
	}
	return config.Load(config.LoadOptions{
		ConfigPath:             f.configPath,
		DataDir:                f.dataDir,
		ProjectDir:             proj,
		ModeOverride:           f.mode,
		TokenOverride:          f.token,
		RotateToken:            f.rotateToken,
		FolderJail:             jailPtr,
		AllowSudo:              sudoPtr,
		CacheMB:                f.cacheMB,
		MaxConcurrency:         f.maxConcurrency,
		LogLevel:               f.logLevel,
		CFToken:                f.cfToken,
		CFBin:                  f.cfBin,
		SystemInstructionsFile: f.systemInstructionsFile,
		SystemInstructionsText: f.systemInstructionsText,
	})
}

func runServer(f cliFlags, store *config.Store, hub *telemetry.Hub, ln net.Listener, port int, dual bool) bool {
	if limit := sysinfo.ApplyAdaptiveMemoryLimit(); limit > 0 {
		hub.Log(telemetry.LevelDebug, "SYS", "Adaptive GOMEMLIMIT=%dMB", limit/(1024*1024))
	}
	st := store.Get()
	redactor := security.NewRedactor(store.Secrets()...)
	hub.SetRedactor(redactor.Scrub)
	var liveInbox *inbox.Queue
	liveInbox = inbox.New(func() {
		if hub.HasSubscribers() {
			hub.Broadcast(telemetry.Event{Type: "inbox_changed", Data: liveInbox.Snapshot()})
		}
	}, redactor.Scrub)
	histStore := openHistoryStore(store.HomeDir(), st.History, redactor.Scrub, hub, liveInbox)
	if histStore != nil {
		defer histStore.Close()
	}

	var wsCache *cache.WorkspaceCache
	wsCache = cache.New(st.CacheMB, func(n int) {
		hub.Log(telemetry.LevelDebug, "CACH", "fsnotify auto-invalidated %d item(s)", n)
		if hub.HasSubscribers() {
			hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: wsCache.Stats()})
		}
	})
	_ = wsCache.StartWatcher(st.ProjectRoot)
	defer wsCache.StopWatcher()
	go wsCache.RefreshAll(st.ProjectRoot, true)

	var uiSrv *webui.Server
	store.SetOnChange(func(_ config.Settings) {
		redactor.Update(store.Secrets())
		if uiSrv != nil {
			uiSrv.SyncCacheTargets(false)
			uiSrv.BroadcastSettings()
		} else {
			hub.Broadcast(telemetry.Event{Type: "state", Data: map[string]bool{"ok": true}})
		}
	})

	gateMgr := gate.NewManager(hub)
	execMgr := initExecManager(store, hub)
	tunMgr := tunnel.NewManager(store.HomeDir(), port, st.CFToken, st.CFBin, func(ts tunnel.State) {
		if ts.PublicURL != "" {
			if !f.quiet && !f.stdio {
				fmt.Fprintf(os.Stderr, "MCP URL: %s/mcp/%s\n", ts.PublicURL, store.Token())
			}
			hub.Log(telemetry.LevelInfo, "TUN", "Cloudflare tunnel ready: %s/mcp/%s", ts.PublicURL, termui.MaskToken(store.Token()))
		} else if ts.Error != "" {
			hub.Log(telemetry.LevelWarn, "TUN", "Cloudflare tunnel %s: %s", ts.Status, ts.Error)
		}
		hub.Broadcast(telemetry.Event{Type: "tunnel_changed", Data: ts})
	})

	access := netinfo.DiscoverAccess(port, f.lan, dual, f.ipv4Only, f.ipv6Only, f.hostname, f.qrURL)
	authMgr := auth.NewManager(store.HomeDir(), store.Token(), func(r *http.Request) string {
		if uiSrv != nil {
			return uiSrv.BaseURL(r)
		}
		return fmt.Sprintf("http://127.0.0.1:%d", port)
	})
	fsSvc := fsops.NewService(store, wsCache)
	safetyEval := safety.NewEvaluator(store.HomeDir(), st.Safety)
	sysCol := sysinfo.NewCollector()
	mcpSrv := mcpserver.New(store, hub, wsCache, fsSvc, execMgr, gateMgr, authMgr, safetyEval, sysCol)
	mcpSrv.SetHistory(histStore)
	mcpSrv.SetRedactor(redactor)
	mcpSrv.SetInbox(liveInbox)
	uiSrv = webui.NewServer(port, store, hub, wsCache, gateMgr, execMgr, tunMgr, authMgr, mcpSrv, safetyEval, sysCol)
	uiSrv.SetRedactor(redactor)
	uiSrv.SetHistory(histStore)
	uiSrv.SetInbox(liveInbox)
	uiSrv.SetLAN(f.lan)
	uiSrv.SetPublicURL(f.publicURL)
	uiSrv.SetStdio(f.stdio)
	uiSrv.SetPprof(f.pprof)
	uiSrv.SetAccess(access)
	uiSrv.SyncCacheTargets(true)

	httpSrv := &http.Server{Handler: uiSrv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var restart atomic.Bool
	if supportsRestart(f) {
		uiSrv.SetRestart(func() { restart.Store(true); stop() })
	}
	go uiSrv.StartTelemetryLoop(ctx)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			hub.Log(telemetry.LevelError, "HTTP", "serve error: %v", err)
		}
	}()

	if !f.noTunnel {
		tunMgr.StartAsync()
	} else {
		tunMgr.Stop()
	}
	logStartup(f, st, store, fsSvc, hub, access)

	if !f.noOpen && !f.stdio {
		go func() {
			time.Sleep(400 * time.Millisecond)
			openBrowser(access.PrimaryURL)
		}()
	}
	if f.stdio {
		if err := mcpSrv.ServeStdio(ctx); err != nil && !errors.Is(err, context.Canceled) {
			hub.Log(telemetry.LevelWarn, "STDIO", "closed: %v", err)
		}
	} else {
		<-ctx.Done()
	}

	activeTerms := execMgr.Count()
	tunMgr.Stop()
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
	execMgr.StopAll()
	stSnap := hub.Stats()
	hub.Log(telemetry.LevelInfo, "SYS", "Shutdown complete (calls=%d, errors=%d, terminals_stopped=%d, uptime=%ds)",
		stSnap.TotalCalls, stSnap.TotalErrors, activeTerms, stSnap.UptimeSec)
	return restart.Load()
}

func openHistoryStore(homeDir string, cfg config.HistoryConfig, scrub func(string) string, hub *telemetry.Hub, liveInbox *inbox.Queue) *history.Store {
	hs, err := history.Open(homeDir, cfg, scrub)
	if err != nil {
		hub.Log(telemetry.LevelWarn, "HIST", "history store unavailable: %v", err)
		return nil
	}
	if hs == nil {
		return nil
	}
	hs.SetErrorCallback(func(op string, hErr error) {
		hub.Log(telemetry.LevelWarn, "HIST", "history %s failed: %v", op, hErr)
	})
	liveInbox.AttachPersistence(historyInboxAdapter{hist: hs})
	return hs
}

func logStartup(f cliFlags, st config.Settings, store *config.Store, fsSvc *fsops.Service, hub *telemetry.Hub, access netinfo.AccessInfo) {
	pub := strings.TrimRight(strings.TrimSpace(f.publicURL), "/")
	bannerPrinted := !f.quiet && !f.stdio && !f.logJSON
	if bannerPrinted {
		termui.PrintBanner(os.Stderr, termui.BannerData{
			Version:    mcpserver.ServerVersion,
			Platform:   runtime.GOOS + "/" + runtime.GOARCH,
			Mode:       string(st.Mode),
			Project:    st.ProjectRoot,
			ConfigPath: store.ConfigINIPath(),
			CacheMB:    st.CacheMB,
			HistoryOn:  st.History.Enabled,
			SSHCount:   len(st.SSHProfiles),
			PublicURL:  pub,
			NoTunnel:   f.noTunnel,
			ShowQR:     !f.noQR,
			Access:     access,
		})
	}
	lvl := telemetry.LevelInfo
	if bannerPrinted {
		lvl = telemetry.LevelDebug
	}
	hub.Log(lvl, "SYS", "cleanRelay_Go v%s (%s/%s) mode=%s port=%d lan=%v dual_stack=%v cache=%dMB",
		mcpserver.ServerVersion, runtime.GOOS, runtime.GOARCH, st.Mode, access.Port, f.lan, access.DualStack, st.CacheMB)
	hub.Log(lvl, "SYS", "Project:   %s (rules=%v)", st.ProjectRoot, fsSvc.DetectInstructionFiles())
	hub.Log(lvl, "SYS", "Dashboard: %s", access.PrimaryURL)
	if pub != "" {
		if !f.quiet && !f.stdio {
			fmt.Fprintf(os.Stderr, "Public MCP URL: %s/mcp/%s\n", pub, store.Token())
		}
		hub.Log(telemetry.LevelInfo, "TUN", "Public MCP ready: %s/mcp/%s", pub, termui.MaskToken(store.Token()))
	}
}

func applyINIRuntimeFlags(f *cliFlags, rt config.RuntimeFlags) {
	if !f.set["port"] && !f.randomPort && rt.Port > 0 {
		f.port = rt.Port
	}
	for _, s := range []struct {
		name string
		val  string
		dst  *string
	}{
		{"bind", rt.Bind, &f.bind},
		{"hostname", rt.Hostname, &f.hostname},
		{"public-url", rt.PublicURL, &f.publicURL},
		{"log-file", rt.LogFile, &f.logFile},
	} {
		if !f.set[s.name] && s.val != "" {
			*s.dst = s.val
		}
	}
	bools := []struct {
		name string
		val  *bool
		dst  *bool
	}{
		{"random-port", rt.RandomPort, &f.randomPort},
		{"lan", rt.LAN, &f.lan},
		{"ipv4-only", rt.IPv4Only, &f.ipv4Only},
		{"ipv6-only", rt.IPv6Only, &f.ipv6Only},
		{"no-tunnel", rt.NoTunnel, &f.noTunnel},
		{"no-qr", rt.NoQR, &f.noQR},
		{"log-json", rt.LogJSON, &f.logJSON},
		{"pprof", rt.Pprof, &f.pprof},
		{"quiet", rt.Quiet, &f.quiet},
		{"no-open", rt.NoOpen, &f.noOpen},
		{"stdio", rt.Stdio, &f.stdio},
	}
	for _, b := range bools {
		if !f.set[b.name] && b.val != nil {
			*b.dst = *b.val
		}
	}
}

func runConfCommand(explicit string) error {
	path, err := config.EnsureConfigINI(explicit)
	if err != nil {
		return err
	}
	bin, args := resolveDefaultEditor()
	fmt.Fprintf(os.Stderr, "Opening %s with %s\n", path, bin)
	cmd := exec.Command(bin, append(args, path)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func resolveDefaultEditor() (string, []string) {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if fields := strings.Fields(os.Getenv(env)); len(fields) > 0 {
			return fields[0], fields[1:]
		}
	}
	if runtime.GOOS == "windows" {
		return "notepad.exe", nil
	}
	for _, cand := range []string{"nano", "vim", "vi"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p, nil
		}
	}
	return "vi", nil
}

func openBrowser(u string) {
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("cmd", "/c", "start", "", u).Start()
	case "darwin":
		_ = exec.Command("open", u).Start()
	default:
		_ = exec.Command("xdg-open", u).Start()
	}
}
