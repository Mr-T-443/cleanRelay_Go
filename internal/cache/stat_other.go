//go:build !unix

package cache

import (
	"fmt"
	"os"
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
	return fileStamp{
		Size:    st.Size(),
		MtimeNs: st.ModTime().UnixNano(),
		RawMode: uint32(st.Mode()),
	}
}

func statFileStamp(path string) (fileStamp, bool, error) {
	st, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, false, err
	}
	return extractFileStamp(st), st.IsDir(), nil
}

func statRegularStamp(path string, st os.FileInfo, maxBytes int64) (fileStamp, error) {
	if st == nil {
		var err error
		st, err = os.Stat(path)
		if err != nil {
			return fileStamp{}, err
		}
	}
	if st.IsDir() {
		return fileStamp{}, fmt.Errorf("%s is a directory", path)
	}
	if maxBytes > 0 && st.Size() > maxBytes {
		return fileStamp{}, fmt.Errorf("file too large (%d bytes, limit %d)", st.Size(), maxBytes)
	}
	return extractFileStamp(st), nil
}
