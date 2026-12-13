//go:build !linux

package sysinfo

import (
	"context"

	"github.com/shirou/gopsutil/v4/cpu"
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

func readCPUTimes(ctx context.Context) (cpuSample, []cpuSample, bool) {
	perCoreRaw, err := cpu.TimesWithContext(ctx, true)
	if err == nil && len(perCoreRaw) > 0 {
		var total cpuSample
		cores := make([]cpuSample, len(perCoreRaw))
		for i, t := range perCoreRaw {
			s := toCPUSample(t)
			cores[i] = s
			total.user += s.user
			total.nice += s.nice
			total.system += s.system
			total.idle += s.idle
			total.iowait += s.iowait
			total.irq += s.irq
			total.softirq += s.softirq
			total.steal += s.steal
		}
		return total, cores, true
	}
	totRaw, err := cpu.TimesWithContext(ctx, false)
	if err != nil || len(totRaw) == 0 {
		return cpuSample{}, nil, false
	}
	return toCPUSample(totRaw[0]), nil, true
}

func toCPUSample(t cpu.TimesStat) cpuSample {
	return cpuSample{
		user: t.User, nice: t.Nice, system: t.System, idle: t.Idle,
		iowait: t.Iowait, irq: t.Irq, softirq: t.Softirq, steal: t.Steal,
	}
}
