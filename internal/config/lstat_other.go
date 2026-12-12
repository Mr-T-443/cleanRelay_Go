//go:build !unix

package config

import "os"

func lstatNotSymlink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink == 0
}

func lstatFinalNotSymlink(path string, needStat bool) (os.FileInfo, bool) {
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	if !needStat {
		return nil, true
	}
	return st, true
}
