package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"cleanrelay/internal/config"
	"cleanrelay/internal/execx"
	"cleanrelay/internal/history"
	"cleanrelay/internal/inbox"
	"cleanrelay/internal/mcpserver"
	"cleanrelay/internal/telemetry"
)

type historyInboxAdapter struct {
	hist *history.Store
}

func (a historyInboxAdapter) SaveMessage(m inbox.Message) {
	_ = a.hist.UpsertInboxMessage(history.InboxRecord{
		ID: m.ID, Text: m.Text, Category: m.Category, Priority: m.Priority,
		Status: m.Status, TargetSession: m.TargetSession, CreatedAt: m.CreatedAt,
		DeliveredAt: m.DeliveredAt, AcknowledgedAt: m.AcknowledgedAt,
		SessionID: m.SessionID, DeliveredTool: m.DeliveredTool, AckNote: m.AckNote,
	})
}

func (a historyInboxAdapter) DeleteMessage(id string) {
	_ = a.hist.DeleteInboxMessage(id)
}

func (a historyInboxAdapter) ClearMessages(onlyAcknowledged bool) {
	_ = a.hist.ClearInboxMessages(onlyAcknowledged)
}

func (a historyInboxAdapter) LoadMessages(limit int) []inbox.Message {
	rows, err := a.hist.LoadInboxMessages(limit)
	if err != nil || len(rows) == 0 {
		return nil
	}
	out := make([]inbox.Message, 0, len(rows))
	for _, r := range rows {
		out = append(out, inbox.Message{
			ID: r.ID, Text: r.Text, Category: r.Category, Priority: r.Priority,
			Status: r.Status, TargetSession: r.TargetSession, CreatedAt: r.CreatedAt,
			DeliveredAt: r.DeliveredAt, AcknowledgedAt: r.AcknowledgedAt,
			SessionID: r.SessionID, DeliveredTool: r.DeliveredTool, AckNote: r.AckNote,
		})
	}
	return out
}

type historyTerminalAdapter struct {
	hist *history.Store
}

func (a historyTerminalAdapter) SaveTerminalSession(s execx.SessionSnapshot) {
	_ = a.hist.UpsertTerminalSession(history.TerminalSessionRecord{
		ID: s.ID, Name: s.Name, Kind: s.Kind, Profile: s.Profile, Host: s.Host,
		Command: s.Command, CWD: s.CWD, Status: s.Status, ExitCode: s.ExitCode,
		Cols: s.Cols, Rows: s.Rows,
		StartedAt: s.StartedAt.UTC().Format(time.RFC3339),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

func (a historyTerminalAdapter) SaveTerminalChunk(sessionID, tsUTC, text string) {
	_ = a.hist.AppendTerminalChunk(sessionID, tsUTC, text)
}

func (a historyTerminalAdapter) LoadTerminalSession(id string) (execx.SessionSnapshot, bool) {
	rec, ok, err := a.hist.GetTerminalSession(id)
	if err != nil || !ok {
		return execx.SessionSnapshot{}, false
	}
	started, _ := time.Parse(time.RFC3339, rec.StartedAt)
	return execx.SessionSnapshot{
		ID: rec.ID, Name: rec.Name, Kind: rec.Kind, Profile: rec.Profile,
		Host: rec.Host, Command: rec.Command, CWD: rec.CWD, Status: rec.Status,
		ExitCode: rec.ExitCode, Cols: rec.Cols, Rows: rec.Rows, StartedAt: started,
	}, true
}

func initExecManager(store *config.Store, hub *telemetry.Hub, histStore *history.Store) *execx.Manager {
	st := store.Get()
	var execMgr *execx.Manager
	execMgr = execx.NewManager(func() {
		if hub.HasSubscribers() && execMgr != nil {
			hub.Broadcast(telemetry.Event{Type: "execs_changed", Data: execMgr.List()})
		}
	})
	execMgr.ConfigureLimits(st.DefaultCmdTimeoutSec, st.MaxCmdTimeoutSec)
	execMgr.ConfigureTerminal(st.Terminal)
	if histStore != nil && st.Terminal.RecordTranscripts {
		execMgr.ConfigurePersistence(historyTerminalAdapter{hist: histStore})
	}
	execMgr.ConfigureSSH(hub, filepath.Join(store.HomeDir(), "known_hosts"), store.LookupSSHProfile)
	execMgr.ConfigureSudo(func() (bool, string) {
		cur := store.Get()
		return cur.AllowSudo, cur.SudoCommand
	})
	return execMgr
}

func runDoctorCommand(f cliFlags) int {
	fmt.Printf("cleanRelay_Go v%s (%s/%s) — Diagnostic Doctor\n\n", mcpserver.ServerVersion, runtime.GOOS, runtime.GOARCH)
	issues := 0
	store, err := loadStore(f, ".")
	if err != nil {
		fmt.Printf("[FAIL] Config load: %v\n", err)
		return 1
	}
	st := store.Get()
	fmt.Printf("[OK]   Config loaded (mode=%s, data_dir=%s, project=%s)\n", st.Mode, store.HomeDir(), st.ProjectRoot)
	if iniPath := store.ConfigINIPath(); iniPath != "" {
		fmt.Printf("[OK]   INI config: %s\n", iniPath)
	} else {
		fmt.Printf("[INFO] INI config: using defaults / config.json\n")
	}

	issues += doctorCheckHistory(store.HomeDir(), st.History)
	doctorCheckBinaries(st.CFBin)
	issues += doctorCheckPort(f, store.INIRuntime())
	doctorCheckSSHProfiles(store)

	if issues > 0 {
		fmt.Printf("\nDoctor finished with %d warning/failure(s).\n", issues)
		return 1
	}
	fmt.Println("\nDoctor passed: all core subsystems ready.")
	return 0
}

func doctorCheckHistory(homeDir string, cfg config.HistoryConfig) int {
	if !cfg.Enabled {
		fmt.Println("[INFO] History DB: disabled in config")
		return 0
	}
	hs, err := history.Open(homeDir, cfg, nil)
	if err != nil {
		fmt.Printf("[FAIL] History DB: %v\n", err)
		return 1
	}
	if hs == nil {
		fmt.Println("[INFO] History DB: SQLite driver unavailable on this platform")
		return 0
	}
	stats := hs.Stats()
	_ = hs.Close()
	fmt.Printf("[OK]   History DB: %s (%d entries, %d sessions, %d KB)\n",
		stats.DBPath, stats.TotalEntries, stats.TotalSessions, stats.DBBytes/1024)
	return 0
}

func doctorCheckBinaries(cfBin string) {
	if cfBin != "" {
		if _, err := os.Stat(cfBin); err == nil {
			fmt.Printf("[OK]   cloudflared (configured): %s\n", cfBin)
		} else {
			fmt.Printf("[WARN] cloudflared (configured missing): %s\n", cfBin)
		}
	} else if p, err := exec.LookPath("cloudflared"); err == nil {
		fmt.Printf("[OK]   cloudflared: %s\n", p)
	} else {
		fmt.Println("[INFO] cloudflared: not in PATH (auto-downloaded on tunnel start)")
	}
	if p, err := exec.LookPath("tailscale"); err == nil {
		fmt.Printf("[OK]   tailscale: %s\n", p)
	}
	if p, err := exec.LookPath("git"); err == nil {
		fmt.Printf("[OK]   git: %s\n", p)
	}
}

func doctorCheckPort(f cliFlags, rt config.RuntimeFlags) int {
	port := f.port
	if port == 0 && !f.randomPort {
		port = rt.Port
	}
	if port <= 0 {
		fmt.Println("[OK]   Port: dynamic (random free port)")
		return 0
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		fmt.Printf("[WARN] Port %d: currently in use (%v)\n", port, err)
		return 1
	}
	_ = ln.Close()
	fmt.Printf("[OK]   Port %d: available\n", port)
	return 0
}

func doctorCheckSSHProfiles(store *config.Store) {
	profs := store.Get().SSHProfiles
	if len(profs) == 0 {
		fmt.Println("[INFO] SSH profiles: none configured")
		return
	}
	mgr := execx.NewManager(nil)
	mgr.ConfigureSSH(nil, filepath.Join(store.HomeDir(), "known_hosts"), store.LookupSSHProfile)
	defer mgr.StopAll()
	for _, p := range profs {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		res := mgr.TestSSH(ctx, execx.ExecParams{Profile: p.Name})
		cancel()
		if res.OK {
			fmt.Printf("[OK]   SSH %s (%s): %dms auth=%s\n", p.Name, res.Target, res.DialMs, res.AuthUsed)
		} else {
			fmt.Printf("[WARN] SSH %s (%s): %s\n", p.Name, res.Target, res.Error)
		}
	}
}
