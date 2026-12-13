//go:build linux

package sysinfo

import (
	"bytes"
	"context"
	"os"
	"strings"
	"syscall"
)

// readHostUptimeAndProcs queries kernel uptime and process count in a single ~2us sysinfo(2)
// syscall, avoiding gopsutil/host.Info's /proc scan and Debian/Armbian lsb_release forks.
func readHostUptimeAndProcs(_ context.Context) (uint64, uint64) {
	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err != nil {
		return 0, 0
	}
	var up uint64
	if si.Uptime > 0 {
		up = uint64(si.Uptime)
	}
	return up, uint64(si.Procs)
}

// collectStaticOS reads hostname, kernel version, arch, and /etc/os-release directly without
// spawning external helpers like lsb_release (which fork 7 subprocesses on Armbian/Debian).
func collectStaticOS(_ context.Context, info *StaticInfo) {
	if hn, err := os.Hostname(); err == nil && hn != "" {
		info.Hostname = hn
	}
	var uts syscall.Utsname
	if err := syscall.Uname(&uts); err == nil {
		if rel := cstrBytes(uts.Release[:]); rel != "" {
			info.Kernel = rel
		}
		if mach := cstrBytes(uts.Machine[:]); mach != "" {
			info.Arch = mach
		}
	}
	parseOSReleaseFile("/etc/os-release", info)
}

func cstrBytes[T ~int8 | ~uint8](raw []T) string {
	buf := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b == 0 {
			break
		}
		buf = append(buf, byte(b))
	}
	return string(buf)
}

func parseOSReleaseFile(path string, info *StaticInfo) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		k, v, ok := bytes.Cut(line, []byte{'='})
		if !ok {
			continue
		}
		val := strings.Trim(strings.TrimSpace(string(v)), `"'`)
		switch string(bytes.TrimSpace(k)) {
		case "ID":
			info.Platform = val
		case "VERSION_ID":
			info.PlatformVer = val
		}
	}
}

// readCPUTimes parses aggregate and per-core CPU counters from /proc/stat in a single
// stack-buffered read, replacing 3 separate gopsutil/cpu calls per live refresh.
func readCPUTimes(_ context.Context) (cpuSample, []cpuSample, bool) {
	var buf [8192]byte
	raw, ok := readSmallProcFile("/proc/stat", buf[:])
	if !ok {
		return cpuSample{}, nil, false
	}
	return parseProcStatCPU(raw)
}

func parseProcStatCPU(raw []byte) (cpuSample, []cpuSample, bool) {
	var total cpuSample
	var cores []cpuSample
	hasTotal := false
	for len(raw) > 0 {
		line, rest, _ := bytes.Cut(raw, []byte{'\n'})
		raw = rest
		if len(line) < 4 || line[0] != 'c' || line[1] != 'p' || line[2] != 'u' {
			if hasTotal {
				break
			}
			continue
		}
		if line[3] == ' ' {
			total = parseCPUStatLine(line[4:])
			hasTotal = true
			continue
		}
		if line[3] >= '0' && line[3] <= '9' {
			_, afterLabel := parseNextTokenField(line, 0)
			cores = append(cores, parseCPUStatLine(line[afterLabel:]))
		}
	}
	return total, cores, hasTotal
}

func parseCPUStatLine(line []byte) cpuSample {
	var vals [8]uint64
	pos := 0
	for i := range vals {
		if pos >= len(line) {
			break
		}
		vals[i], pos = parseNextUint64Field(line, pos)
	}
	return cpuSample{
		user:    float64(vals[0]),
		nice:    float64(vals[1]),
		system:  float64(vals[2]),
		idle:    float64(vals[3]),
		iowait:  float64(vals[4]),
		irq:     float64(vals[5]),
		softirq: float64(vals[6]),
		steal:   float64(vals[7]),
	}
}
