//go:build unix && !darwin && !freebsd

package cache

import "syscall"

func statTimesNs(raw *syscall.Stat_t) (mtimeNs, ctimeNs int64) {
	return raw.Mtim.Nano(), raw.Ctim.Nano()
}
