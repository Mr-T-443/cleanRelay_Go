//go:build !linux

package sysinfo

import (
	"context"

	"github.com/shirou/gopsutil/v4/host"
)

func readHostUptimeAndProcs(ctx context.Context) (uint64, uint64) {
	if hi, err := host.InfoWithContext(ctx); err == nil && hi != nil {
		return hi.Uptime, hi.Procs
	}
	if up, err := host.UptimeWithContext(ctx); err == nil {
		return up, 0
	}
	return 0, 0
}

func collectStaticOS(ctx context.Context, info *StaticInfo) {
	if h, err := host.InfoWithContext(ctx); err == nil && h != nil {
		info.Hostname = h.Hostname
		info.Platform = h.Platform
		info.PlatformVer = h.PlatformVersion
		info.Kernel = h.KernelVersion
		if h.KernelArch != "" {
			info.Arch = h.KernelArch
		}
	}
}
