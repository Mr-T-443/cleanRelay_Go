package webui

import (
	"cleanrelay/internal/tunnel"
	"net/http/httptest"
	"testing"
)

func TestRestartProviders(t *testing.T) {
	off := tunnel.State{Provider: "cloudflare", Status: "stopped"}
	if restartProvider("", off) != "" || restartProvider("https://a.ts.net.evil.test", off) != "" {
		t.Fatal("disabled tunnel exposed")
	}
	if restartProvider("https://host.x.ts.net:443", off) != "Tailscale" {
		t.Fatal("missing Funnel")
	}
	if restartProvider("", tunnel.State{Provider: "cloudflare", Mode: "quick", Status: "running"}) != "Cloudflare Quick Tunnel" {
		t.Fatal("missing quick tunnel")
	}
}

func TestServiceRestartAuthorization(t *testing.T) {
	h, admin := newTestWebUI(t)
	for _, tc := range []struct {
		key, peer string
		want      int
	}{{"", "127.0.0.1:443", 401}, {admin, "203.0.113.4:8011", 404}, {admin, "127.0.0.1:443", 409}} {
		req := httptest.NewRequest("POST", "http://127.0.0.1:9494/api/service/restart", nil)
		req.RemoteAddr = tc.peer
		req.Header.Set("X-Web2Pc-Admin", tc.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s got %d want %d", tc.peer, w.Code, tc.want)
		}
	}
}
