//go:build !linux

package sysinfo

import (
	"os"

	"github.com/shirou/gopsutil/v4/process"
)

var selfProc *process.Process

func sampleSelfProcessLocked() (float64, float64, int32, int32) {
	if selfProc == nil {
		if p, err := process.NewProcess(int32(os.Getpid())); err == nil {
			selfProc = p
		}
	}
	if selfProc == nil {
		return 0, 0, 0, 0
	}
	var rssMB, cpuPct float64
	var fds, threads int32
	if mi, err := selfProc.MemoryInfo(); err == nil && mi != nil {
		rssMB = round1Dec(float64(mi.RSS) / (1024 * 1024))
	}
	if pct, err := selfProc.Percent(0); err == nil {
		cpuPct = round1Dec(pct)
	}
	if n, err := selfProc.NumFDs(); err == nil {
		fds = n
	}
	if t, err := selfProc.NumThreads(); err == nil {
		threads = t
	}
	return rssMB, cpuPct, fds, threads
}
