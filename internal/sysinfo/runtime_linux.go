//go:build linux

package sysinfo

import (
	"bytes"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const linuxUserHZ = 100.0

var (
	prevSelfTicks uint64
	prevSelfAt    time.Time
	hasPrevSelf   bool
)

// sampleSelfProcessLocked reads RSS, process CPU%, open FDs, and thread count directly
// from /proc/self/{statm,stat,status,fd} using stack buffers (zero gopsutil overhead).
func sampleSelfProcessLocked() (float64, float64, int32, int32) {
	rssMB := readProcSelfRSSMB()
	ticks, threads := readProcSelfStat()
	if threads <= 0 {
		threads = readProcSelfStatusThreads()
	}
	cpuPct := computeSelfCPUPctLocked(ticks, time.Now())
	fds := countProcSelfFDs()
	return rssMB, cpuPct, fds, threads
}

func readSmallProcFile(path string, buf []byte) ([]byte, bool) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, false
	}
	n, rErr := syscall.Read(fd, buf)
	_ = syscall.Close(fd)
	if rErr != nil || n <= 0 {
		return nil, false
	}
	return buf[:n], true
}

func readProcSelfRSSMB() float64 {
	var buf [128]byte
	raw, ok := readSmallProcFile("/proc/self/statm", buf[:])
	if !ok {
		return 0
	}
	_, pos := parseNextUint64Field(raw, 0)
	rssPages, _ := parseNextUint64Field(raw, pos)
	if rssPages == 0 {
		return 0
	}
	return round1Dec(float64(rssPages*uint64(os.Getpagesize())) / (1024 * 1024))
}

func readProcSelfStat() (uint64, int32) {
	var buf [512]byte
	raw, ok := readSmallProcFile("/proc/self/stat", buf[:])
	if !ok {
		return 0, 0
	}
	closeParen := bytes.LastIndexByte(raw, ')')
	if closeParen < 0 || closeParen+2 >= len(raw) {
		return 0, 0
	}
	rest := raw[closeParen+2:]
	return extractProcStatFields(rest)
}

func extractProcStatFields(rest []byte) (uint64, int32) {
	var utime, stime, threads uint64
	pos := 0
	for field := 0; field <= 17 && pos < len(rest); field++ {
		val, next := parseNextTokenField(rest, pos)
		pos = next
		switch field {
		case 11:
			utime = parseASCIIUint64(val)
		case 12:
			stime = parseASCIIUint64(val)
		case 17:
			threads = parseASCIIUint64(val)
		}
	}
	return utime + stime, int32(threads)
}

func readProcSelfStatusThreads() int32 {
	var buf [2048]byte
	raw, ok := readSmallProcFile("/proc/self/status", buf[:])
	if !ok {
		return 0
	}
	prefix := []byte("Threads:")
	idx := bytes.Index(raw, prefix)
	if idx < 0 {
		return 0
	}
	v, _ := parseNextUint64Field(raw, idx+len(prefix))
	return int32(v)
}

func computeSelfCPUPctLocked(curTicks uint64, now time.Time) float64 {
	if !hasPrevSelf {
		prevSelfTicks = curTicks
		prevSelfAt = now
		hasPrevSelf = true
		return 0
	}
	dt := now.Sub(prevSelfAt).Seconds()
	prev := prevSelfTicks
	prevSelfTicks = curTicks
	prevSelfAt = now
	if dt <= 0.05 || curTicks < prev {
		return 0
	}
	cpuSec := float64(curTicks-prev) / linuxUserHZ
	return round1Dec((cpuSec / dt) * 100.0)
}

func countProcSelfFDs() int32 {
	fd, err := syscall.Open("/proc/self/fd", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0
	}
	defer func() { _ = syscall.Close(fd) }()
	var buf [4096]byte
	var count int32
	for {
		n, rErr := syscall.ReadDirent(fd, buf[:])
		if n <= 0 || rErr != nil {
			break
		}
		count += countDirentEntries(buf[:n])
	}
	if count > 0 {
		count-- // exclude the /proc/self/fd handle itself
	}
	return count
}

func countDirentEntries(buf []byte) int32 {
	var count int32
	for off := 0; off < len(buf); {
		reclen, ok := direntRecLen(buf[off:])
		if !ok || off+reclen > len(buf) {
			break
		}
		if isNumericDirentName(buf[off : off+reclen]) {
			count++
		}
		off += reclen
	}
	return count
}

func direntRecLen(entry []byte) (int, bool) {
	const hdrSize = int(unsafe.Offsetof(syscall.Dirent{}.Name))
	if len(entry) < hdrSize {
		return 0, false
	}
	d := (*syscall.Dirent)(unsafe.Pointer(&entry[0]))
	if d.Reclen == 0 {
		return 0, false
	}
	return int(d.Reclen), true
}

func isNumericDirentName(entry []byte) bool {
	const nameOff = int(unsafe.Offsetof(syscall.Dirent{}.Name))
	if len(entry) <= nameOff {
		return false
	}
	c := entry[nameOff]
	return c >= '0' && c <= '9'
}

func parseNextTokenField(b []byte, pos int) ([]byte, int) {
	for pos < len(b) && (b[pos] == ' ' || b[pos] == '\t') {
		pos++
	}
	start := pos
	for pos < len(b) && b[pos] != ' ' && b[pos] != '\t' && b[pos] != '\n' && b[pos] != '\r' {
		pos++
	}
	return b[start:pos], pos
}

func parseNextUint64Field(b []byte, pos int) (uint64, int) {
	tok, next := parseNextTokenField(b, pos)
	return parseASCIIUint64(tok), next
}

func parseASCIIUint64(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		v = v*10 + uint64(c-'0')
	}
	return v
}
