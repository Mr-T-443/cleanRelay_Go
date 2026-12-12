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
