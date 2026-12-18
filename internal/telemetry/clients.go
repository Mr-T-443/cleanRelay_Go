package telemetry

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	dnsCacheTTL      = 10 * time.Minute
	dnsLookupTimeout = 1500 * time.Millisecond
	maxDNSCacheSize  = 256
)

// ClientRecord holds rich metadata, capabilities, network info, and live activity for a connected MCP client.
type ClientRecord struct {
	Service        string    `json:"service,omitempty"`
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Version        string    `json:"version"`
	Protocol       string    `json:"protocol"`
	Transport      string    `json:"transport"`
	Remote         string    `json:"remote"`
	PeerAddr       string    `json:"peer_addr,omitempty"`
	Hostname       string    `json:"hostname,omitempty"`
	DNSStatus      string    `json:"dns_status,omitempty"`
	Ingress        string    `json:"ingress,omitempty"`
	UserAgent      string    `json:"user_agent,omitempty"`
	Origin         string    `json:"origin,omitempty"`
	Country        string    `json:"country,omitempty"`
	TailscaleUser  string    `json:"tailscale_user,omitempty"`
	Capabilities   []string  `json:"capabilities,omitempty"`
	LastMethod     string    `json:"last_method,omitempty"`
	LastTool       string    `json:"last_tool,omitempty"`
	FirstSeen      time.Time `json:"first_seen"`
	LastSeen       time.Time `json:"last_seen"`
	Requests       int64     `json:"requests"`
	ToolCalls      int64     `json:"tool_calls"`
	Errors         int64     `json:"errors"`
	AvgLatencyMs   int64     `json:"avg_latency_ms"`
	TotalReqBytes  int64     `json:"total_req_bytes"`
	TotalRespBytes int64     `json:"total_resp_bytes"`
}

// ClientUpdate carries optional incremental metadata observed on an MCP request or handshake.
type ClientUpdate struct {
	Name          string
	Version       string
	Protocol      string
	Transport     string
	Remote        string
	PeerAddr      string
	Ingress       string
	UserAgent     string
	Origin        string
	Country       string
	TailscaleUser string
	Capabilities  []string
	LastMethod    string
	LastTool      string
}

type clientState struct {
	rec            ClientRecord
	lastSeenNs     atomic.Int64
	requests       atomic.Int64
	toolCalls      atomic.Int64
	errors         atomic.Int64
	totalLatencyMs atomic.Int64
	totalReqBytes  atomic.Int64
	totalRespBytes atomic.Int64
}

type dnsCacheEntry struct {
	hostname  string
	status    string
	expiresAt time.Time
	inFlight  bool
}

// RecordClient updates basic client identity and activity (backward-compatible wrapper).
func (h *Hub) RecordClient(id, name, version, protocol, transport, remote string) {
	h.RecordClientMeta(id, ClientUpdate{
		Name: name, Version: version, Protocol: protocol,
		Transport: transport, Remote: remote,
	})
}

// RecordClientMeta updates rich client metadata, capabilities, and triggers async rDNS if needed.
func (h *Hub) RecordClientMeta(id string, u ClientUpdate) {
	if id == "" {
		id = u.Name + "@" + u.Remote
	}
	now := time.Now()
	nowNs := now.UnixNano()
	if h.tryBumpClientFast(id, u, nowNs) {
		return
	}
	var lookupIP string
	h.mu.Lock()
	st, ok := h.clients[id]
	metaChanged := !ok
	if !ok {
		st = &clientState{rec: ClientRecord{ID: id, FirstSeen: now}}
		applyClientUpdate(&st.rec, u)
		h.clients[id] = st
	} else {
		metaChanged = applyClientUpdate(&st.rec, u)
	}
	st.lastSeenNs.Store(nowNs)
	st.requests.Add(1)
	lookupIP = h.applyCachedOrScheduleDNSLocked(&st.rec, now)
	h.mu.Unlock()

	if lookupIP != "" {
		go h.resolveClientDNSAsync(lookupIP)
	}
	if metaChanged {
		h.version.Add(1)
		if h.subCount.Load() > 0 {
			h.Broadcast(Event{Type: "clients_changed", Data: h.ListClients()})
		}
	}
}

func (h *Hub) tryBumpClientFast(id string, u ClientUpdate, nowNs int64) bool {
	h.mu.RLock()
	st, ok := h.clients[id]
	if !ok || clientMetaNeedsUpdate(st.rec, u) {
		h.mu.RUnlock()
		return false
	}
	st.lastSeenNs.Store(nowNs)
	st.requests.Add(1)
	h.mu.RUnlock()
	return true
}

func clientMetaNeedsUpdate(rec ClientRecord, u ClientUpdate) bool {
	if stringFieldNeedsUpdate(rec.Name, u.Name) ||
		stringFieldNeedsUpdate(rec.Version, u.Version) ||
		stringFieldNeedsUpdate(rec.Protocol, u.Protocol) ||
		stringFieldNeedsUpdate(rec.Transport, u.Transport) ||
		stringFieldNeedsUpdate(rec.Remote, u.Remote) ||
		stringFieldNeedsUpdate(rec.PeerAddr, u.PeerAddr) {
		return true
	}
	return clientExtraFieldsNeedUpdate(rec, u)
}

func clientExtraFieldsNeedUpdate(rec ClientRecord, u ClientUpdate) bool {
	if stringFieldNeedsUpdate(rec.Ingress, u.Ingress) ||
		stringFieldNeedsUpdate(rec.UserAgent, u.UserAgent) ||
		stringFieldNeedsUpdate(rec.Origin, u.Origin) ||
		stringFieldNeedsUpdate(rec.Country, u.Country) ||
		stringFieldNeedsUpdate(rec.TailscaleUser, u.TailscaleUser) ||
		stringFieldNeedsUpdate(rec.LastMethod, u.LastMethod) ||
		stringFieldNeedsUpdate(rec.LastTool, u.LastTool) {
		return true
	}
	return len(u.Capabilities) > 0 && !slices.Equal(rec.Capabilities, u.Capabilities)
}

func stringFieldNeedsUpdate(cur, next string) bool {
	return next != "" && cur != next
}

func applyClientUpdate(rec *ClientRecord, u ClientUpdate) bool {
	pairs := [12][2]*string{
		{&rec.Name, &u.Name}, {&rec.Version, &u.Version}, {&rec.Protocol, &u.Protocol},
		{&rec.Transport, &u.Transport}, {&rec.PeerAddr, &u.PeerAddr}, {&rec.Ingress, &u.Ingress},
		{&rec.UserAgent, &u.UserAgent}, {&rec.Origin, &u.Origin}, {&rec.Country, &u.Country},
		{&rec.TailscaleUser, &u.TailscaleUser}, {&rec.LastMethod, &u.LastMethod}, {&rec.LastTool, &u.LastTool},
	}
	changed := false
	for _, p := range pairs {
		if setIfChanged(p[0], *p[1]) {
			changed = true
		}
	}
	if setIfChanged(&rec.Remote, u.Remote) {
		rec.Hostname = ""
		rec.DNSStatus = ""
		changed = true
	}
	if len(u.Capabilities) > 0 && !slices.Equal(rec.Capabilities, u.Capabilities) {
		rec.Capabilities = slices.Clone(u.Capabilities)
		changed = true
	}
	return changed
}

func setIfChanged(dst *string, val string) bool {
	if val == "" || *dst == val {
		return false
	}
	*dst = val
	return true
}

func (h *Hub) recordClientAuditLocked(entry AuditEntry, nowNs int64) {
	if entry.SessionID == "" {
		return
	}
	st := h.clients[entry.SessionID]
	if st == nil {
		return
	}
	if entry.From != "" && entry.From != "unknown" {
		st.rec.Service = entry.From
	}
	st.toolCalls.Add(1)
	if isAuditFailureStatus(entry.Status) {
		st.errors.Add(1)
	}
	if entry.DurationMs > 0 {
		st.totalLatencyMs.Add(entry.DurationMs)
	}
	if entry.Usage.ReqBytes > 0 {
		st.totalReqBytes.Add(int64(entry.Usage.ReqBytes))
	}
	if entry.Usage.RespBytes > 0 {
		st.totalRespBytes.Add(int64(entry.Usage.RespBytes))
	}
	if entry.Tool != "" {
		st.rec.LastTool = entry.Tool
	}
	st.lastSeenNs.Store(nowNs)
}

func isAuditFailureStatus(status string) bool {
	return status == "error" || status == "denied" || status == "timeout" ||
		status == "blocked_safety" || status == "blocked_readonly" || status == "blocked_jail"
}

func (h *Hub) ListClients() []ClientRecord {
	h.mu.RLock()
	out := make([]ClientRecord, 0, len(h.clients))
	for _, st := range h.clients {
		out = append(out, snapshotClientState(st))
	}
	h.mu.RUnlock()
	slices.SortFunc(out, func(a, b ClientRecord) int {
		return b.LastSeen.Compare(a.LastSeen)
	})
	return out
}

func snapshotClientState(st *clientState) ClientRecord {
	cp := st.rec
	if len(st.rec.Capabilities) > 0 {
		cp.Capabilities = slices.Clone(st.rec.Capabilities)
	}
	if ns := st.lastSeenNs.Load(); ns > 0 {
		cp.LastSeen = time.Unix(0, ns)
	}
	cp.Requests = st.requests.Load()
	cp.ToolCalls = st.toolCalls.Load()
	cp.Errors = st.errors.Load()
	if cp.ToolCalls > 0 {
		cp.AvgLatencyMs = st.totalLatencyMs.Load() / cp.ToolCalls
	}
	cp.TotalReqBytes = st.totalReqBytes.Load()
	cp.TotalRespBytes = st.totalRespBytes.Load()
	return cp
}

// RefreshClientDNS clears the rDNS cache and re-triggers asynchronous hostname lookups for connected clients.
func (h *Hub) RefreshClientDNS() int {
	now := time.Now()
	var ips []string
	h.mu.Lock()
	clear(h.dnsCache)
	seen := make(map[string]struct{}, len(h.clients))
	for _, st := range h.clients {
		st.rec.Hostname = ""
		st.rec.DNSStatus = ""
		ip := h.applyCachedOrScheduleDNSLocked(&st.rec, now)
		if ip != "" {
			if _, dup := seen[ip]; !dup {
				seen[ip] = struct{}{}
				ips = append(ips, ip)
			}
		}
	}
	h.mu.Unlock()
	for _, ip := range ips {
		go h.resolveClientDNSAsync(ip)
	}
	h.version.Add(1)
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "clients_changed", Data: h.ListClients()})
	}
	return len(ips)
}

func (h *Hub) applyCachedOrScheduleDNSLocked(rec *ClientRecord, now time.Time) string {
	ip := normalizeLookupIP(rec.Remote)
	if ip == "" {
		if rec.DNSStatus == "" {
			rec.DNSStatus = "skipped"
		}
		return ""
	}
	if ip == "127.0.0.1" || ip == "::1" {
		rec.Hostname = "localhost"
		rec.DNSStatus = "ok"
		return ""
	}
	if ent, ok := h.dnsCache[ip]; ok && (ent.inFlight || now.Before(ent.expiresAt)) {
		rec.Hostname = ent.hostname
		rec.DNSStatus = ent.status
		return ""
	}
	if len(h.dnsCache) >= maxDNSCacheSize {
		clear(h.dnsCache)
	}
	h.dnsCache[ip] = dnsCacheEntry{status: "pending", inFlight: true}
	rec.DNSStatus = "pending"
	return ip
}

func normalizeLookupIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "stdio" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	addr, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return ""
	}
	return addr.Unmap().String()
}

func (h *Hub) resolveClientDNSAsync(ip string) {
	ctx, cancel := context.WithTimeout(context.Background(), dnsLookupTimeout)
	defer cancel()
	names, err := net.DefaultResolver.LookupAddr(ctx, ip)
	host := ""
	status := "none"
	if err == nil && len(names) > 0 {
		host = strings.TrimSuffix(strings.TrimSpace(names[0]), ".")
		if host != "" {
			status = "ok"
		}
	}
	exp := time.Now().Add(dnsCacheTTL)

	h.mu.Lock()
	h.dnsCache[ip] = dnsCacheEntry{hostname: host, status: status, expiresAt: exp, inFlight: false}
	changed := false
	for _, st := range h.clients {
		if normalizeLookupIP(st.rec.Remote) == ip {
			if st.rec.Hostname != host || st.rec.DNSStatus != status {
				st.rec.Hostname = host
				st.rec.DNSStatus = status
				changed = true
			}
		}
	}
	h.mu.Unlock()

	if changed {
		h.version.Add(1)
		if h.subCount.Load() > 0 {
			h.Broadcast(Event{Type: "clients_changed", Data: h.ListClients()})
		}
	}
}
