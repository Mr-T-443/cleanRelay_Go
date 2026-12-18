package fsops

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"
)

var skipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".venv":        true,
	"__pycache__":  true,
	"dist":         true,
	"build":        true,
	".next":        true,
	"target":       true,
}

func isBinaryBytes(b []byte) bool {
	if len(b) > 8192 {
		b = b[:8192]
	}
	return bytes.IndexByte(b, 0) >= 0
}
func (s *Service) fileBytes(path string) ([]byte, error) {
	return readBounded(path, s.store.MaxFileSizeBytes())
}

func readBounded(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return readWithInfo(path, info, limit)
}

func readWithInfo(path string, info os.FileInfo, limit int64) ([]byte, error) {
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if limit <= 0 || info.Size() > limit {
		return nil, fmt.Errorf("file too large (%d bytes, limit %d)", info.Size(), limit)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readContents(file, limit)
}

func readContents(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file too large (limit %d)", limit)
	}
	return data, err
}

func addFileDetails(sb *strings.Builder, raw []byte) {
	count := 0
	if !isBinaryBytes(raw) {
		count = len(splitRawLines(string(raw)))
	}
	fmt.Fprintf(sb, "sha256: %x\nlines: %d\n", sha256.Sum256(raw), count)
}
