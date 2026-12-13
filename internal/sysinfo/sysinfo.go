package sysinfo

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/sensors"
)

const liveTTL = 1500 * time.Millisecond

type StaticInfo struct {
	Hostname    string `json:"hostname"`
	OS          string `json:"os"`
	Platform    string `json:"platform,omitempty"`
	PlatformVer string `json:"platform_version,omitempty"`
	Kernel      string `json:"kernel,omitempty"`
	Arch        string `json:"arch"`
	CPUModel    string `json:"cpu_model,omitempty"`
	Cores       int    `json:"cores"`
	Threads     int    `json:"threads"`
}

type DiskSummary struct {
	Mount   string  `json:"mount"`
	FSType  string  `json:"fs_type,omitempty"`
	Kind    string  `json:"kind,omitempty"`
	TotalGB float64 `json:"total_gb"`
	UsedGB  float64 `json:"used_gb"`
	FreeGB  float64 `json:"free_gb"`
	UsedPct float64 `json:"used_pct"`
}

type NetSummary struct {
	Name        string  `json:"name"`
	Up          bool    `json:"up"`
	IPv4        bool    `json:"ipv4"`
	IPv6        bool    `json:"ipv6"`
	RxBytes     uint64  `json:"rx_bytes"`
	TxBytes     uint64  `json:"tx_bytes"`
	RxKBps      float64 `json:"rx_kbps"`
	TxKBps      float64 `json:"tx_kbps"`
	PacketsRecv uint64  `json:"packets_recv"`
	PacketsSent uint64  `json:"packets_sent"`
	ErrIn       uint64  `json:"err_in"`
	ErrOut      uint64  `json:"err_out"`
}

type Snapshot struct {
	Static        StaticInfo    `json:"static"`
	LiveAt        time.Time     `json:"live_at"`
	CPUPct        float64       `json:"cpu_pct"`
	PerCoreCPU    []float64     `json:"per_core_cpu,omitempty"`
	CPUUserPct    float64       `json:"cpu_user_pct"`
	CPUSystemPct  float64       `json:"cpu_system_pct"`
	CPUIOWaitPct  float64       `json:"cpu_iowait_pct"`
	CPUIdlePct    float64       `json:"cpu_idle_pct"`
	Load1         float64       `json:"load_1"`
	Load5         float64       `json:"load_5"`
	Load15        float64       `json:"load_15"`
	MemTotalMB    uint64        `json:"mem_total_mb"`
	MemUsedMB     uint64        `json:"mem_used_mb"`
	MemAvailMB    uint64        `json:"mem_avail_mb"`
	MemCachedMB   uint64        `json:"mem_cached_mb"`
	MemBuffersMB  uint64        `json:"mem_buffers_mb"`
	MemPct        float64       `json:"mem_pct"`
	SwapTotalMB   uint64        `json:"swap_total_mb"`
	SwapUsedMB    uint64        `json:"swap_used_mb"`
	SwapPct       float64       `json:"swap_pct"`
	DiskReadKBps  float64       `json:"disk_read_kbps"`
	DiskWriteKBps float64       `json:"disk_write_kbps"`
	DiskIOPS      float64       `json:"disk_iops"`
	NetRxKBps     float64       `json:"net_rx_kbps"`
	NetTxKBps     float64       `json:"net_tx_kbps"`
	Procs         uint64        `json:"procs"`
	TempC         float64       `json:"temp_c,omitempty"`
	UptimeSec     uint64        `json:"uptime_sec"`
	Disks         []DiskSummary `json:"disks,omitempty"`
	Nets          []NetSummary  `json:"nets,omitempty"`
}

type netSample struct {
	rx uint64
	tx uint64
	at time.Time
}

type diskIOSample struct {
	readBytes  uint64
	writeBytes uint64
	ops        uint64
	at         time.Time
}

type nowHeaderCache struct {
	sec     int64
	full    string
	compact string
}

type Collector struct {
	staticOnce sync.Once
	staticInfo StaticInfo
	nowCache   atomic.Pointer[nowHeaderCache]

	mu          sync.Mutex
	lastLive    time.Time
	cached      Snapshot
	refreshing  atomic.Bool
	prevNet      map[string]netSample
	prevDisk     diskIOSample
	hasPrevDisk  bool
	prevCPU      cpuSample
	prevCPUCores []cpuSample
	hasPrevCPU   bool
}

type cpuSample struct {
	user    float64
	nice    float64
	system  float64
	idle    float64
	iowait  float64
	irq     float64
	softirq float64
	steal   float64
}

func NewCollector() *Collector {
	return &Collector{prevNet: make(map[string]netSample)}
}

func (c *Collector) cachedNowHeaders() *nowHeaderCache {
	now := time.Now()
	sec := now.Unix()
	if cur := c.nowCache.Load(); cur != nil && cur.sec == sec {
		return cur
	}
	var fullBuf [64]byte
	fb := append(fullBuf[:0], "[HostTime: "...)
	fb = now.AppendFormat(fb, "2006-01-02 15:04:05 MST (-07:00)")
	fb = append(fb, ']')
	var compBuf [32]byte
	cb := append(compBuf[:0], "[HostTime: "...)
	cb = now.AppendFormat(cb, "15:04:05 MST")
	cb = append(cb, ']')
	next := &nowHeaderCache{sec: sec, full: string(fb), compact: string(cb)}
	c.nowCache.Store(next)
	return next
}

// NowHeader returns the host date, time, timezone, and UTC offset (1s atomic cache).
func (c *Collector) NowHeader() string {
	return c.cachedNowHeaders().full
}

// CompactNowHeader returns a shorter time-only header for repeat calls within a session.
func (c *Collector) CompactNowHeader() string {
	return c.cachedNowHeaders().compact
}

func (c *Collector) Snapshot() Snapshot {
	c.staticOnce.Do(func() {
		c.staticInfo = collectStatic()
	})

	c.mu.Lock()
	if !c.lastLive.IsZero() {
		snap := c.cached
		stale := time.Since(c.lastLive) >= liveTTL
		c.mu.Unlock()
		if stale && c.refreshing.CompareAndSwap(false, true) {
			go c.refreshLiveAsync()
		}
		return snap
	}
	snap := c.collectLiveLocked(c.staticInfo)
	c.cached = snap
	c.lastLive = time.Now()
	c.mu.Unlock()
	return snap
}

func (c *Collector) refreshLiveAsync() {
	defer c.refreshing.Store(false)
	c.mu.Lock()
	snap := c.collectLiveLocked(c.staticInfo)
	c.cached = snap
	c.lastLive = time.Now()
	c.mu.Unlock()
}

func (c *Collector) CompactSummary() string {
	s := c.Snapshot()
	lines := []string{
		fmt.Sprintf("[HostSys static | live_at=%s]", s.LiveAt.Format("15:04:05 MST")),
		formatOSLine(s.Static),
		formatCPURAMLine(s),
	}
	if d := formatDisksLine(s.Disks); d != "" {
		lines = append(lines, d)
	}
	if n := formatNetsLine(s.Nets); n != "" {
		lines = append(lines, n)
	}
	return strings.Join(lines, "\n")
}

func collectStatic() StaticInfo {
	info := StaticInfo{OS: runtime.GOOS, Arch: runtime.GOARCH}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	collectStaticOS(ctx, &info)
	if cpus, err := cpu.InfoWithContext(ctx); err == nil && len(cpus) > 0 {
		info.CPUModel = strings.TrimSpace(cpus[0].ModelName)
	}
	if n, err := cpu.CountsWithContext(ctx, false); err == nil {
		info.Cores = n
	}
	if n, err := cpu.CountsWithContext(ctx, true); err == nil {
		info.Threads = n
	}
	return info
}

func (c *Collector) collectLiveLocked(st StaticInfo) Snapshot {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	now := time.Now()
	snap := Snapshot{Static: st, LiveAt: now}
	c.collectCPULocked(ctx, &snap)
	collectLoadAndHost(ctx, &snap)
	collectMemory(ctx, &snap)
	snap.TempC = sampleMaxTempC(ctx)
	snap.Disks = collectDisks(ctx)
	snap.DiskReadKBps, snap.DiskWriteKBps, snap.DiskIOPS = c.collectDiskIOLocked(ctx, now)
	snap.Nets, snap.NetRxKBps, snap.NetTxKBps = c.collectNetsLocked(ctx, now)
	return snap
}

func (c *Collector) collectCPULocked(ctx context.Context, snap *Snapshot) {
	total, cores, ok := readCPUTimes(ctx)
	if !ok {
		return
	}
	if !c.hasPrevCPU {
		c.prevCPU = total
		c.prevCPUCores = cores
		c.hasPrevCPU = true
		snap.CPUPct = cpuSampleBusyPct(total, cpuSample{})
		if len(cores) > 0 {
			snap.PerCoreCPU = make([]float64, len(cores))
			for i, core := range cores {
				snap.PerCoreCPU[i] = cpuSampleBusyPct(core, cpuSample{})
			}
		}
		return
	}
	applyCPUBreakdown(snap, total, c.prevCPU)
	if len(cores) > 0 {
		snap.PerCoreCPU = make([]float64, len(cores))
		for i, core := range cores {
			var prev cpuSample
			if i < len(c.prevCPUCores) {
				prev = c.prevCPUCores[i]
			}
			snap.PerCoreCPU[i] = cpuSampleBusyPct(core, prev)
		}
	}
	c.prevCPU = total
	c.prevCPUCores = cores
}

func applyCPUBreakdown(snap *Snapshot, cur, prev cpuSample) {
	dUser := max(0.0, (cur.user+cur.nice)-(prev.user+prev.nice))
	dSys := max(0.0, (cur.system+cur.irq+cur.softirq)-(prev.system+prev.irq+prev.softirq))
	dIO := max(0.0, cur.iowait-prev.iowait)
	dIdle := max(0.0, cur.idle-prev.idle)
	dSteal := max(0.0, cur.steal-prev.steal)
	total := dUser + dSys + dIO + dIdle + dSteal
	if total <= 0 {
		return
	}
	busy := total - dIdle - dIO
	snap.CPUPct = round1Dec(max(0.0, (busy/total)*100))
	snap.CPUUserPct = round1Dec((dUser / total) * 100)
	snap.CPUSystemPct = round1Dec((dSys / total) * 100)
	snap.CPUIOWaitPct = round1Dec((dIO / total) * 100)
	snap.CPUIdlePct = round1Dec((dIdle / total) * 100)
}

func cpuSampleBusyPct(cur, prev cpuSample) float64 {
	dUser := max(0.0, (cur.user+cur.nice)-(prev.user+prev.nice))
	dSys := max(0.0, (cur.system+cur.irq+cur.softirq)-(prev.system+prev.irq+prev.softirq))
	dIO := max(0.0, cur.iowait-prev.iowait)
	dIdle := max(0.0, cur.idle-prev.idle)
	dSteal := max(0.0, cur.steal-prev.steal)
	total := dUser + dSys + dIO + dIdle + dSteal
	if total <= 0 {
		return 0
	}
	busy := total - dIdle - dIO
	return round1Dec(max(0.0, (busy/total)*100))
}

func collectLoadAndHost(ctx context.Context, snap *Snapshot) {
	if avg, err := load.AvgWithContext(ctx); err == nil && avg != nil {
		snap.Load1 = round2Dec(avg.Load1)
		snap.Load5 = round2Dec(avg.Load5)
		snap.Load15 = round2Dec(avg.Load15)
	}
	snap.UptimeSec, snap.Procs = readHostUptimeAndProcs(ctx)
}

func (c *Collector) collectDiskIOLocked(ctx context.Context, now time.Time) (float64, float64, float64) {
	counters, err := disk.IOCountersWithContext(ctx)
	if err != nil || len(counters) == 0 {
		return 0, 0, 0
	}
	var readB, writeB, ops uint64
	for name, st := range counters {
		if isDiskPartitionName(name) {
			continue
		}
		readB += st.ReadBytes
		writeB += st.WriteBytes
		ops += st.ReadCount + st.WriteCount
	}
	cur := diskIOSample{readBytes: readB, writeBytes: writeB, ops: ops, at: now}
	if !c.hasPrevDisk {
		c.prevDisk = cur
		c.hasPrevDisk = true
		return 0, 0, 0
	}
	dt := now.Sub(c.prevDisk.at).Seconds()
	prev := c.prevDisk
	c.prevDisk = cur
	if dt <= 0.05 {
		return 0, 0, 0
	}
	var rk, wk, iops float64
	if readB >= prev.readBytes {
		rk = float64(readB-prev.readBytes) / 1024.0 / dt
	}
	if writeB >= prev.writeBytes {
		wk = float64(writeB-prev.writeBytes) / 1024.0 / dt
	}
	if ops >= prev.ops {
		iops = float64(ops-prev.ops) / dt
	}
	return round1Dec(rk), round1Dec(wk), round1Dec(iops)
}

func isDiskPartitionName(name string) bool {
	if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") {
		return true
	}
	if strings.HasPrefix(name, "nvme") {
		return strings.Contains(name, "p")
	}
	if strings.HasPrefix(name, "sd") || strings.HasPrefix(name, "vd") || strings.HasPrefix(name, "xvd") {
		last := name[len(name)-1]
		return last >= '0' && last <= '9'
	}
	return false
}

func sampleMaxTempC(ctx context.Context) float64 {
	temps, err := sensors.TemperaturesWithContext(ctx)
	if err != nil || len(temps) == 0 {
		return 0
	}
	var best float64
	for _, t := range temps {
		if t.Temperature <= 0 || t.Temperature > 130 {
			continue
		}
		if (isCPUTempSensor(t.SensorKey) || best == 0) && t.Temperature > best {
			best = t.Temperature
		}
	}
	return round1Dec(best)
}

func isCPUTempSensor(sensorKey string) bool {
	key := strings.ToLower(sensorKey)
	for _, marker := range []string{"coretemp", "package", "cpu", "k10temp"} {
		if strings.Contains(key, marker) {
			return true
		}
	}
	return false
}

func collectMemory(ctx context.Context, snap *Snapshot) {
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		snap.MemTotalMB = vm.Total / (1024 * 1024)
		snap.MemUsedMB = vm.Used / (1024 * 1024)
		snap.MemAvailMB = vm.Available / (1024 * 1024)
		snap.MemCachedMB = vm.Cached / (1024 * 1024)
		snap.MemBuffersMB = vm.Buffers / (1024 * 1024)
		snap.MemPct = round1Dec(vm.UsedPercent)
	}
	if sw, err := mem.SwapMemoryWithContext(ctx); err == nil {
		snap.SwapTotalMB = sw.Total / (1024 * 1024)
		snap.SwapUsedMB = sw.Used / (1024 * 1024)
		snap.SwapPct = round1Dec(sw.UsedPercent)
	}
}

func collectDisks(ctx context.Context) []DiskSummary {
	parts, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []DiskSummary
	for _, p := range parts {
		if seen[p.Mountpoint] || isVirtualFS(p.Fstype) {
			continue
		}
		u, uErr := disk.UsageWithContext(ctx, p.Mountpoint)
		if uErr != nil || u.Total == 0 {
			continue
		}
		seen[p.Mountpoint] = true
		out = append(out, DiskSummary{
			Mount:   p.Mountpoint,
			FSType:  p.Fstype,
			Kind:    detectDiskKind(p.Device),
			TotalGB: round1Dec(float64(u.Total) / (1024 * 1024 * 1024)),
			UsedGB:  round1Dec(float64(u.Used) / (1024 * 1024 * 1024)),
			FreeGB:  round1Dec(float64(u.Free) / (1024 * 1024 * 1024)),
			UsedPct: round1Dec(u.UsedPercent),
		})
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func (c *Collector) collectNetsLocked(ctx context.Context, now time.Time) ([]NetSummary, float64, float64) {
	ifaces, err := gnet.InterfacesWithContext(ctx)
	if err != nil {
		return nil, 0, 0
	}
	ioMap := loadNetIOMap(ctx)
	var out []NetSummary
	var totalRx, totalTx float64
	for _, ifc := range ifaces {
		if isLoopbackFlag(ifc.Flags) {
			continue
		}
		v4, v6 := detectIPFamilies(ifc.Addrs)
		if !v4 && !v6 {
			continue
		}
		item := NetSummary{Name: ifc.Name, Up: hasFlag(ifc.Flags, "up"), IPv4: v4, IPv6: v6}
		if stat, ok := ioMap[ifc.Name]; ok {
			rxK, txK := c.computeNetRateLocked(ifc.Name, stat.BytesRecv, stat.BytesSent, now)
			item.RxBytes, item.TxBytes = stat.BytesRecv, stat.BytesSent
			item.RxKBps, item.TxKBps = rxK, txK
			item.PacketsRecv, item.PacketsSent = stat.PacketsRecv, stat.PacketsSent
			item.ErrIn, item.ErrOut = stat.Errin, stat.Errout
			totalRx += rxK
			totalTx += txK
		}
		out = append(out, item)
		if len(out) >= 8 {
			break
		}
	}
	return out, round1Dec(totalRx), round1Dec(totalTx)
}

func loadNetIOMap(ctx context.Context) map[string]gnet.IOCountersStat {
	stats, err := gnet.IOCountersWithContext(ctx, true)
	if err != nil {
		return nil
	}
	m := make(map[string]gnet.IOCountersStat, len(stats))
	for _, s := range stats {
		m[s.Name] = s
	}
	return m
}

func (c *Collector) computeNetRateLocked(name string, rx, tx uint64, now time.Time) (float64, float64) {
	prev, ok := c.prevNet[name]
	c.prevNet[name] = netSample{rx: rx, tx: tx, at: now}
	if !ok {
		return 0, 0
	}
	dt := now.Sub(prev.at).Seconds()
	if dt <= 0.05 {
		return 0, 0
	}
	var rxK, txK float64
	if rx >= prev.rx {
		rxK = float64(rx-prev.rx) / 1024.0 / dt
	}
	if tx >= prev.tx {
		txK = float64(tx-prev.tx) / 1024.0 / dt
	}
	return round1Dec(rxK), round1Dec(txK)
}

func detectDiskKind(device string) string {
	if runtime.GOOS != "linux" || !strings.HasPrefix(device, "/dev/") {
		return ""
	}
	base := strings.TrimPrefix(device, "/dev/")
	base = strings.TrimRight(base, "0123456789")
	base = strings.TrimSuffix(base, "p")
	raw, err := os.ReadFile(filepath.Join("/sys/block", base, "queue/rotational"))
	if err != nil {
		return ""
	}
	switch strings.TrimSpace(string(raw)) {
	case "0":
		return "SSD"
	case "1":
		return "HDD"
	default:
		return ""
	}
}

func isVirtualFS(fs string) bool {
	switch strings.ToLower(fs) {
	case "tmpfs", "devtmpfs", "proc", "sysfs", "cgroup", "cgroup2", "overlay", "squashfs", "debugfs", "tracefs":
		return true
	default:
		return false
	}
}

func isLoopbackFlag(flags []string) bool { return hasFlag(flags, "loopback") }

func hasFlag(flags []string, want string) bool {
	for _, f := range flags {
		if strings.EqualFold(f, want) {
			return true
		}
	}
	return false
}

func detectIPFamilies(addrs []gnet.InterfaceAddr) (bool, bool) {
	var v4, v6 bool
	for _, a := range addrs {
		ipStr := strings.SplitN(a.Addr, "/", 2)[0]
		ip := net.ParseIP(ipStr)
		if ip == nil {
			continue
		}
		if ip.To4() != nil {
			v4 = true
		} else {
			v6 = true
		}
	}
	return v4, v6
}

func formatOSLine(st StaticInfo) string {
	distro := strings.TrimSpace(st.Platform + " " + st.PlatformVer)
	if distro == "" {
		distro = st.OS
	}
	return fmt.Sprintf("OS: %s (%s) | Kernel: %s | Arch: %s | Host: %s", distro, st.OS, st.Kernel, st.Arch, st.Hostname)
}

func formatCPURAMLine(s Snapshot) string {
	model := s.Static.CPUModel
	if model == "" {
		model = s.Static.Arch
	}
	return fmt.Sprintf("CPU: %s (%dc/%dt, %.0f%%) | RAM: %d/%d MB avail (%.0f%% used) | Up: %ds",
		model, s.Static.Cores, s.Static.Threads, s.CPUPct, s.MemAvailMB, s.MemTotalMB, s.MemPct, s.UptimeSec)
}

func formatDisksLine(disks []DiskSummary) string {
	if len(disks) == 0 {
		return ""
	}
	parts := make([]string, 0, len(disks))
	for _, d := range disks {
		kind := ""
		if d.Kind != "" {
			kind = " " + d.Kind
		}
		parts = append(parts, fmt.Sprintf("%s(%.0f/%.0fGB%s)", d.Mount, d.FreeGB, d.TotalGB, kind))
	}
	return "Disks: " + strings.Join(parts, ", ")
}

func formatNetsLine(nets []NetSummary) string {
	if len(nets) == 0 {
		return ""
	}
	parts := make([]string, 0, len(nets))
	for _, n := range nets {
		st := "down"
		if n.Up {
			st = "up"
		}
		fam := "v4"
		if n.IPv4 && n.IPv6 {
			fam = "v4/v6"
		} else if n.IPv6 {
			fam = "v6"
		}
		parts = append(parts, fmt.Sprintf("%s(%s,%s)", n.Name, st, fam))
	}
	return "Net: " + strings.Join(parts, ", ")
}

