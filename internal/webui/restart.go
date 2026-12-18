package webui

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"cleanrelay/internal/telemetry"
	"cleanrelay/internal/tunnel"
)

func (s *Server) SetRestart(fn func()) { s.restart = fn }

func restartProvider(public string, t tunnel.State) string {
	u, err := url.Parse(public)
	if err == nil && strings.HasSuffix(strings.ToLower(u.Hostname()), ".ts.net") {
		return "Tailscale"
	}
	if t.Provider == "cloudflare" && t.Status != "stopped" && t.Status != "disabled" {
		if t.Mode == "named" {
			return "Cloudflare Named Tunnel"
		}
		return "Cloudflare Quick Tunnel"
	}
	return ""
}

func (s *Server) handleServiceRestart(w http.ResponseWriter, r *http.Request) {
	s.requestRestart(w, r, true, r.URL.Query().Get("tunnel") == "1")
}

func (s *Server) handleRestartTunnel(w http.ResponseWriter, r *http.Request) {
	s.requestRestart(w, r, false, true)
}

func (s *Server) restartSupported(relay, network bool, provider string) bool {
	return (!relay || s.restart != nil) && (!network || provider != "")
}

func (s *Server) requestRestart(w http.ResponseWriter, r *http.Request, relay, network bool) {
	provider := restartProvider(s.publicURL, s.tunnel.State())
	if !s.restartSupported(relay, network, provider) {
		writeJSON(w, 409, map[string]string{"error": "Restart unavailable for this configuration"})
		return
	}
	if !s.restarting.CompareAndSwap(false, true) {
		writeJSON(w, 409, map[string]string{"error": "Restart in progress"})
		return
	}
	if network && provider == "Tailscale" {
		if !s.restartTailscale(w, r) {
			s.restarting.Store(false)
			return
		}
	} else if network && !relay {
		s.tunnel.StartAsync()
	}
	s.hub.Log(telemetry.LevelInfo, "SYS", "Admin restart requested: relay=%t network=%t provider=%s", relay, network, provider)
	writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	if relay {
		// The server drains this response before replacing the process.
		s.restart()
	} else {
		s.restarting.Store(false)
	}
}

func (s *Server) restartTailscale(w http.ResponseWriter, r *http.Request) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, "systemctl", "--no-ask-password", "restart", "tailscaled.service").Run()
	if err == nil {
		return true
	}
	s.hub.Log(telemetry.LevelWarn, "TUN", "Tailscale restart failed: %v", err)
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not restart tailscaled.service. Check systemd and service permissions. CleanRelay is still running."})
	return false
}
