//go:build unix

package config

import (
	"os"
	"syscall"
)

// lstatNotSymlink checks that path exists and is not a symlink using a stack-allocated
// syscall.Stat_t (avoiding *os.fileStat heap allocations for intermediate components).
func lstatNotSymlink(path string) bool {
	var raw syscall.Stat_t
	if err := syscall.Lstat(path, &raw); err != nil {
		return false
	}
	return (raw.Mode & syscall.S_IFMT) != syscall.S_IFLNK
}

func lstatFinalNotSymlink(path string, needStat bool) (os.FileInfo, bool) {
	if !needStat {
		return nil, lstatNotSymlink(path)
	}
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	return st, true
}
