package mcpserver

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"cleanrelay/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	hdrKeyCFIP      = http.CanonicalHeaderKey("Cf-Connecting-Ip")
	hdrKeyCFRay     = http.CanonicalHeaderKey("Cf-Ray")
	hdrKeyCFCountry = http.CanonicalHeaderKey("Cf-Ipcountry")
	hdrKeyXFF       = http.CanonicalHeaderKey("X-Forwarded-For")
	hdrKeyTSFunnel  = http.CanonicalHeaderKey("Tailscale-Funnel-Request")
	hdrKeyTSUser    = http.CanonicalHeaderKey("Tailscale-User-Login")
	hdrKeyMCPSessID = http.CanonicalHeaderKey("Mcp-Session-Id")
	hdrKeyMCPProto  = http.CanonicalHeaderKey("Mcp-Protocol-Version")
	hdrKeyUserAgent = http.CanonicalHeaderKey("User-Agent")
	hdrKeyOrigin    = http.CanonicalHeaderKey("Origin")
	tsV4Range       = netip.MustParsePrefix("100.64.0.0/10")
	tsV6Range       = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

type remoteMeta struct {
	service       string
	remote        string
	peerAddr      string
	transport     string
	sessionKey    string
	ingress       string
	userAgent     string
	origin        string
	country       string
	tailscaleUser string
	protocol      string
}

func extractRemoteMeta(r *http.Request, transport string) remoteMeta {
	peer, isLoop := fastLoopbackPeer(r.RemoteAddr)
	if !isLoop {
		peer = extractIPFromAddr(r.RemoteAddr)
	}
	cfIP := strings.TrimSpace(firstHeader(r.Header, hdrKeyCFIP))
	xffIP := firstForwardedIP(firstHeader(r.Header, hdrKeyXFF))
	remote := cfIP
	if remote == "" {
		remote = xffIP
	}
	if remote == "" {
		remote = peer
	}
	skey := strings.TrimSpace(firstHeader(r.Header, hdrKeyMCPSessID))
	if skey == "" {
		skey = defaultSessionKey(transport, remote)
	}
	ingress := classifyProxyHeaderIngress(r.Header)
	if ingress == "" {
		if isLoop {
			ingress = "Localhost"
		} else {
			ingress = classifyAddrIngress(peer, remote)
		}
	}
	return remoteMeta{
		remote:        remote,
		peerAddr:      peer,
		transport:     transport,
		sessionKey:    skey,
		ingress:       ingress,
		userAgent:     trimLimit(firstHeader(r.Header, hdrKeyUserAgent), 160),
		origin:        trimLimit(firstHeader(r.Header, hdrKeyOrigin), 120),
		country:       strings.TrimSpace(firstHeader(r.Header, hdrKeyCFCountry)),
		tailscaleUser: strings.TrimSpace(firstHeader(r.Header, hdrKeyTSUser)),
		protocol:      strings.TrimSpace(firstHeader(r.Header, hdrKeyMCPProto)),
	}
}

func fastLoopbackPeer(addr string) (string, bool) {
	if strings.HasPrefix(addr, "127.0.0.1:") || addr == "127.0.0.1" {
		return "127.0.0.1", true
	}
	if strings.HasPrefix(addr, "[::1]:") || addr == "::1" || addr == "[::1]" {
		return "::1", true
	}
	return "", false
}

func defaultSessionKey(transport, remote string) string {
	if transport == "streamable-http" {
		if remote == "127.0.0.1" {
			return "streamable-http:127.0.0.1"
		}
		if remote == "::1" {
			return "streamable-http:::1"
		}
	}
	return transport + ":" + remote
}

func extractIPFromAddr(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(addr)
}

func firstForwardedIP(raw string) string {
	if raw == "" {
		return ""
	}
	first, _, _ := strings.Cut(raw, ",")
	return extractIPFromAddr(strings.TrimSpace(first))
}

func classifyClientIngress(h http.Header, peer, remote string) string {
	if proxyIngress := classifyProxyHeaderIngress(h); proxyIngress != "" {
		return proxyIngress
	}
	return classifyAddrIngress(peer, remote)
}

func classifyProxyHeaderIngress(h http.Header) string {
	if firstHeader(h, hdrKeyCFRay) != "" || firstHeader(h, hdrKeyCFIP) != "" {
		return "Cloudflare Tunnel"
	}
	if firstHeader(h, hdrKeyTSFunnel) != "" {
		return "Tailscale Funnel"
	}
	if firstHeader(h, hdrKeyXFF) != "" {
		return "Reverse Proxy"
	}
	return ""
}

func classifyAddrIngress(peer, remote string) string {
	addr, err := netip.ParseAddr(strings.Trim(peer, "[]"))
	if err != nil {
		addr, err = netip.ParseAddr(strings.Trim(remote, "[]"))
	}
	if err != nil {
		return "Direct"
	}
	addr = addr.Unmap()
	switch {
	case addr.IsLoopback():
		return "Localhost"
	case tsV4Range.Contains(addr) || tsV6Range.Contains(addr):
		return "Tailscale Tailnet"
	case addr.IsPrivate() || addr.IsLinkLocalUnicast():
		return "Direct LAN"
	default:
		return "Public Direct"
	}
}

func trimLimit(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) > maxLen {
		return s[:maxLen]
	}
	return s
}

func (m remoteMeta) toClientUpdate(name, ver, proto, method, tool string, caps []string) telemetry.ClientUpdate {
	if proto == "" {
		proto = m.protocol
	}
	service := m.service
	if service == "" {
		service = resolveSource("", telemetry.ClientRecord{Name: name, Origin: m.origin, UserAgent: m.userAgent})
	}
	if service == "unknown" {
		service = ""
	}
	return telemetry.ClientUpdate{Service: service,
		Name:          name,
		Version:       ver,
		Protocol:      proto,
		Transport:     m.transport,
		Remote:        m.remote,
		PeerAddr:      m.peerAddr,
		Ingress:       m.ingress,
		UserAgent:     m.userAgent,
		Origin:        m.origin,
		Country:       m.country,
		TailscaleUser: m.tailscaleUser,
		Capabilities:  caps,
		LastMethod:    method,
		LastTool:      tool,
	}
}

func extractClientCapabilities(c *mcp.ClientCapabilities) []string {
	if c == nil {
		return nil
	}
	var out []string
	if r := rootsCapabilityLabel(c); r != "" {
		out = append(out, r)
	}
	if c.Sampling != nil {
		out = append(out, "sampling")
	}
	if c.Elicitation != nil {
		out = append(out, "elicitation")
	}
	out = appendMapKeysPrefixed(out, "ext:", c.Extensions)
	out = appendMapKeysPrefixed(out, "exp:", c.Experimental)
	slices.Sort(out)
	return out
}

func rootsCapabilityLabel(c *mcp.ClientCapabilities) string {
	if c.Roots.ListChanged || (c.RootsV2 != nil && c.RootsV2.ListChanged) {
		return "roots:listChanged"
	}
	if c.RootsV2 != nil {
		return "roots"
	}
	return ""
}

func appendMapKeysPrefixed(dst []string, prefix string, m map[string]any) []string {
	for k := range m {
		dst = append(dst, prefix+k)
	}
	return dst
}

func (s *Server) requestMeta(r *http.Request, transport string) remoteMeta {
	m := extractRemoteMeta(r, transport)
	if strings.HasPrefix(m.sessionKey, "oauth:") || strings.HasPrefix(m.sessionKey, "service:") {
		m.sessionKey = "session:" + m.sessionKey
	}
	if s.auth == nil {
		return m
	}
	id, host := s.auth.RegistrationHint(r)
	if id != "" {
		m.service = serviceSignal(host)
		if strings.TrimSpace(firstHeader(r.Header, hdrKeyMCPSessID)) == "" {
			m.sessionKey = "oauth:" + id
		}
	}
	return m
}
