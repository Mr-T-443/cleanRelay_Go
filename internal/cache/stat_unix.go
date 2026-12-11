//go:build unix

package cache

import (
	"os"
	"syscall"
)

type fileStamp struct {
	Dev     uint64
	Ino     uint64
	Size    int64
	MtimeNs int64
	CtimeNs int64
	Mode    os.FileMode
}

func extractFileStamp(st os.FileInfo) fileStamp {
	fs := fileStamp{
		Size:    st.Size(),
		MtimeNs: st.ModTime().UnixNano(),
		Mode:    st.Mode(),
	}
	if raw, ok := st.Sys().(*syscall.Stat_t); ok && raw != nil {
		fs.Dev = uint64(raw.Dev)
		fs.Ino = uint64(raw.Ino)
		fs.CtimeNs = raw.Ctim.Nano()
	}
	return fs
}
