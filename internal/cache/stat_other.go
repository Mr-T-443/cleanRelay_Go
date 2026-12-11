//go:build !unix

package cache

import "os"

type fileStamp struct {
	Dev     uint64
	Ino     uint64
	Size    int64
	MtimeNs int64
	CtimeNs int64
	Mode    os.FileMode
}

func extractFileStamp(st os.FileInfo) fileStamp {
	return fileStamp{
		Size:    st.Size(),
		MtimeNs: st.ModTime().UnixNano(),
		Mode:    st.Mode(),
	}
}
