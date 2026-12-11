//go:build unix

package cache

import (
	"fmt"
	"os"
	"syscall"
)

type fileStamp struct {
	Dev     uint64
	Ino     uint64
	Size    int64
	MtimeNs int64
	CtimeNs int64
	RawMode uint32
}

func extractFileStamp(st os.FileInfo) fileStamp {
	fs := fileStamp{
		Size:    st.Size(),
		MtimeNs: st.ModTime().UnixNano(),
		RawMode: uint32(st.Mode()),
	}
	if raw, ok := st.Sys().(*syscall.Stat_t); ok && raw != nil {
		fs.Dev = uint64(raw.Dev)
		fs.Ino = uint64(raw.Ino)
		fs.CtimeNs = raw.Ctim.Nano()
		fs.RawMode = uint32(raw.Mode)
	}
	return fs
}

func statFileStamp(path string) (fileStamp, bool, error) {
	var raw syscall.Stat_t
	if err := syscall.Stat(path, &raw); err != nil {
		return fileStamp{}, false, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	isDir := (raw.Mode & syscall.S_IFMT) == syscall.S_IFDIR
	return fileStamp{
		Dev:     uint64(raw.Dev),
		Ino:     uint64(raw.Ino),
		Size:    raw.Size,
		MtimeNs: raw.Mtim.Nano(),
		CtimeNs: raw.Ctim.Nano(),
		RawMode: uint32(raw.Mode),
	}, isDir, nil
}

func statRegularStamp(path string, st os.FileInfo, maxBytes int64) (fileStamp, error) {
	if st != nil {
		if st.IsDir() {
			return fileStamp{}, fmt.Errorf("%s is a directory", path)
		}
		if maxBytes > 0 && st.Size() > maxBytes {
			return fileStamp{}, fmt.Errorf("file too large (%d bytes, limit %d)", st.Size(), maxBytes)
		}
		return extractFileStamp(st), nil
	}
	stamp, isDir, err := statFileStamp(path)
	if err != nil {
		return fileStamp{}, err
	}
	if isDir {
		return fileStamp{}, fmt.Errorf("%s is a directory", path)
	}
	if maxBytes > 0 && stamp.Size > maxBytes {
		return fileStamp{}, fmt.Errorf("file too large (%d bytes, limit %d)", stamp.Size, maxBytes)
	}
	return stamp, nil
}
