// Package history provides append-only JSONL storage for MCP sessions, tool calls,
// arguments, responses, errors, and live user guidance with daily/size rotation,
// crash-safe tail recovery, retention pruning, and fast indexed search.
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cleanrelay/internal/config"
)

const (
	defaultQueryLimit   = 25
	maxQueryLimit       = 200
	defaultMaxOutBytes  = 256 * 1024
	maxSegmentBytes     = 16 * 1024 * 1024
	pruneEveryNInserts  = 500
	sessionFlushEveryN  = 64
	asyncQueueCap       = 2048
	asyncMaxBatch       = 256
	asyncCoalesceWait   = 4 * time.Millisecond
	maxLineScanBytes    = 8 * 1024 * 1024
	initialTailScanSize = 64 * 1024
)

// SessionRecord captures metadata for an AI client session.
type SessionRecord struct {
	SessionID     string `json:"session_id"`
	ClientName    string `json:"client_name"`
	ClientVersion string `json:"client_version"`
	Hostname      string `json:"hostname"`
	InitialCWD    string `json:"initial_cwd"`
	CreatedAt     string `json:"created_at,omitempty"`
	LastSeenAt    string `json:"last_seen_at,omitempty"`
	CallCount     int64  `json:"call_count,omitempty"`
}

// EntryRecord represents a single persisted tool execution.
type EntryRecord struct {
	ID            int64  `json:"id"`
	SessionID     string `json:"session_id"`
	TimestampUTC  string `json:"timestamp_utc"`
	ToolName      string `json:"tool_name"`
	Target        string `json:"target"`
	ArgumentsJSON string `json:"arguments_json"`
	OutputText    string `json:"output_text"`
	IsError       bool   `json:"is_error"`
	DurationMs    int64  `json:"duration_ms"`
	Elevated      bool   `json:"elevated"`
	Status        string `json:"status,omitempty"`
	Decision      string `json:"decision,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	WorkingDir    string `json:"working_dir,omitempty"`
	CacheHit      bool   `json:"cache_hit,omitempty"`
}

// EntrySummary is a compact representation returned in list/search views.
type EntrySummary struct {
	ID            int64  `json:"id"`
	SessionID     string `json:"session_id"`
	TimestampUTC  string `json:"timestamp_utc"`
	ToolName      string `json:"tool_name"`
	Target        string `json:"target"`
	ArgumentsJSON string `json:"arguments_json"`
	Snippet       string `json:"snippet"`
	IsError       bool   `json:"is_error"`
	DurationMs    int64  `json:"duration_ms"`
	Elevated      bool   `json:"elevated"`
	Status        string `json:"status,omitempty"`
	Decision      string `json:"decision,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	WorkingDir    string `json:"working_dir,omitempty"`
	CacheHit      bool   `json:"cache_hit,omitempty"`
}

// Stats holds aggregate counts and storage size for the JSONL history store.
type Stats struct {
	Enabled       bool   `json:"enabled"`
	StorageFormat string `json:"storage_format"`
	DBPath        string `json:"db_path"`
	SegmentFiles  int    `json:"segment_files"`
	TotalSessions int64  `json:"total_sessions"`
	TotalEntries  int64  `json:"total_entries"`
	ErrorEntries  int64  `json:"error_entries"`
	ElevatedCount int64  `json:"elevated_count"`
	WriteErrors   int64  `json:"write_errors"`
	InboxMessages int64  `json:"inbox_messages"`
	DBBytes       int64  `json:"db_bytes"`
}

type segmentMeta struct {
	id       int32
	name     string
	path     string
	day      string
	size     int64
	readMu   sync.Mutex
	readFile *os.File
}

func (seg *segmentMeta) openRead() *os.File {
	if seg == nil {
		return nil
	}
	seg.readMu.Lock()
	defer seg.readMu.Unlock()
	if seg.readFile != nil {
		return seg.readFile
	}
	f, err := os.Open(seg.path)
	if err != nil {
		return nil
	}
	seg.readFile = f
	return f
}

func (seg *segmentMeta) closeRead() {
	if seg == nil {
		return
	}
	seg.readMu.Lock()
	if seg.readFile != nil {
		_ = seg.readFile.Close()
		seg.readFile = nil
	}
	seg.readMu.Unlock()
}

type asyncWriteItem struct {
	rec   EntryRecord
	flush chan struct{}
}

type pendingIndexItem struct {
	id       int64
	offset   int64
	length   int32
	segID    int32
	sess     string
	tool     string
	target   string
	ts       string
	isError  bool
	elevated bool
}

// Store manages append-only JSONL history files with micro-batched commits and a pointer-free in-memory index.
type Store struct {
	dir     string
	cfg     config.HistoryConfig
	scrubFn func(string) string

	writeMu      sync.Mutex
	activeFile   *os.File
	activeBW     *bufio.Writer
	activeSegID  int32
	activeDay    string
	activeSize   int64
	nextID       int64
	encodeBuf    []byte
	pendingItems []pendingIndexItem
	dirtySess    map[string]struct{}
	sessDirtyCnt int
	sessFile     *os.File
	inboxFile    *os.File
	sessWrites   int
	inboxWrites  int
	inserts      int64

	idxMu      sync.RWMutex
	segments   map[int32]*segmentMeta
	segOrder   []int32
	nextSegID  int32
	entries    []callIndexEntry
	sessIntern strIntern32
	toolIntern strIntern16
	tgtIntern  strIntern16
	sessions   map[string]*SessionRecord
	inbox      map[string]InboxRecord
	inboxOrder []string

	closeMu       sync.RWMutex
	closed        bool
	writeCh       chan asyncWriteItem
	writerDone    chan struct{}
	pendingWrites atomic.Int64

	totalSessions atomic.Int64
	totalEntries  atomic.Int64
	errorEntries  atomic.Int64
	elevatedCount atomic.Int64
	writeErrors   atomic.Int64
	inboxMessages atomic.Int64
	totalBytes    atomic.Int64
	segmentCount  atomic.Int64
	onErr         atomic.Pointer[func(string, error)]
}

// Open initializes the JSONL history directory at cfg.DBPath (or <homeDir>/history).
func Open(homeDir string, cfg config.HistoryConfig, scrubFn func(string) string) (*Store, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	dir := resolveHistoryDir(homeDir, cfg.DBPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create history dir: %w", err)
	}
	_ = os.Chmod(dir, 0o700)

	s := &Store{
		dir:          dir,
		cfg:          cfg,
		scrubFn:      scrubFn,
		encodeBuf:    make([]byte, 0, 8192),
		pendingItems: make([]pendingIndexItem, 0, 64),
		dirtySess:    make(map[string]struct{}, 8),
		segments:     make(map[int32]*segmentMeta),
		sessIntern:   newStrIntern32(),
		toolIntern:   newStrIntern16(),
		tgtIntern:    newStrIntern16(),
		sessions:     make(map[string]*SessionRecord),
		inbox:        make(map[string]InboxRecord),
		writeCh:      make(chan asyncWriteItem, asyncQueueCap),
		writerDone:   make(chan struct{}),
	}
	if err := s.loadAllFromDisk(); err != nil {
		return nil, err
	}
	s.pruneLocked()
	s.refreshCounters()
	go s.asyncWriterLoop()
	return s, nil
}

func resolveHistoryDir(homeDir, configured string) string {
	p := strings.TrimSpace(configured)
	if p == "" {
		return filepath.Join(homeDir, "history")
	}
	low := strings.ToLower(p)
	if strings.HasSuffix(low, ".db") || strings.HasSuffix(low, ".sqlite") || strings.HasSuffix(low, ".sqlite3") {
		return filepath.Join(filepath.Dir(p), "history")
	}
	return p
}

// SetErrorCallback registers an optional callback invoked on history persistence errors.
func (s *Store) SetErrorCallback(fn func(op string, err error)) {
	if s == nil {
		return
	}
	if fn == nil {
		s.onErr.Store(nil)
		return
	}
	s.onErr.Store(&fn)
}

func (s *Store) reportError(op string, err error) {
	if s == nil || err == nil {
		return
	}
	s.writeErrors.Add(1)
	if fn := s.onErr.Load(); fn != nil && *fn != nil {
		(*fn)(op, err)
	}
}

// Flush blocks until all previously queued async writes have been flushed to disk.
func (s *Store) Flush() {
	if s == nil || s.pendingWrites.Load() == 0 {
		return
	}
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return
	}
	done := make(chan struct{})
	s.writeCh <- asyncWriteItem{flush: done}
	s.closeMu.RUnlock()
	<-done
}

// Close flushes pending writes, syncs open JSONL files, and releases descriptors.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil
	}
	s.closed = true
	close(s.writeCh)
	s.closeMu.Unlock()
	<-s.writerDone

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.flushDirtySessionsLocked()
	s.closeOpenWriteFilesLocked()
	s.closeAllReadFiles()
	return nil
}

func (s *Store) closeOpenWriteFilesLocked() {
	if s.activeBW != nil {
		_ = s.activeBW.Flush()
	}
	if s.activeFile != nil {
		_ = s.activeFile.Sync()
		_ = s.activeFile.Close()
		s.activeFile = nil
		s.activeBW = nil
	}
	if s.sessFile != nil {
		_ = s.sessFile.Sync()
		_ = s.sessFile.Close()
		s.sessFile = nil
	}
	if s.inboxFile != nil {
		_ = s.inboxFile.Sync()
		_ = s.inboxFile.Close()
		s.inboxFile = nil
	}
}

func (s *Store) closeAllReadFiles() {
	s.idxMu.RLock()
	segs := make([]*segmentMeta, 0, len(s.segments))
	for _, seg := range s.segments {
		segs = append(segs, seg)
	}
	s.idxMu.RUnlock()
	for _, seg := range segs {
		seg.closeRead()
	}
}

// Dir returns the directory path holding JSONL history files.
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// Stats returns lock-free aggregate counts and storage size.
func (s *Store) Stats() Stats {
	if s == nil {
		return Stats{Enabled: false, StorageFormat: "jsonl"}
	}
	return Stats{
		Enabled:       true,
		StorageFormat: "jsonl",
		DBPath:        s.dir,
		SegmentFiles:  int(s.segmentCount.Load()),
		TotalSessions: s.totalSessions.Load(),
		TotalEntries:  s.totalEntries.Load(),
		ErrorEntries:  s.errorEntries.Load(),
		ElevatedCount: s.elevatedCount.Load(),
		WriteErrors:   s.writeErrors.Load(),
		InboxMessages: s.inboxMessages.Load(),
		DBBytes:       s.totalBytes.Load(),
	}
}

func (s *Store) loadAllFromDisk() error {
	if err := s.loadSessionsFile(); err != nil {
		return err
	}
	if err := s.loadInboxFile(); err != nil {
		return err
	}
	return s.loadCallSegments()
}

func (s *Store) loadCallSegments() error {
	dirEntries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("read history dir: %w", err)
	}
	var names []string
	for _, de := range dirEntries {
		if !de.IsDir() && isCallSegmentName(de.Name()) {
			names = append(names, de.Name())
		}
	}
	slices.Sort(names)
	sessCounts := make(map[string]int64, 8)
	sessLastTS := make(map[string]string, 8)
	for _, name := range names {
		if err := s.indexSegmentFile(name, sessCounts, sessLastTS); err != nil {
			s.reportError("load_segment", err)
		}
	}
	s.reconcileLoadedSessions(sessCounts, sessLastTS)
	return nil
}

func (s *Store) reconcileLoadedSessions(counts map[string]int64, lastTS map[string]string) {
	for sid, cnt := range counts {
		ts := lastTS[sid]
		sess, ok := s.sessions[sid]
		if !ok {
			s.sessions[sid] = &SessionRecord{SessionID: sid, CreatedAt: ts, LastSeenAt: ts, CallCount: cnt}
			continue
		}
		if cnt > sess.CallCount {
			sess.CallCount = cnt
		}
		if ts != "" && ts > sess.LastSeenAt {
			sess.LastSeenAt = ts
		}
	}
}

func isCallSegmentName(name string) bool {
	return strings.HasPrefix(name, "calls-") && strings.HasSuffix(name, ".jsonl")
}

func extractDayFromSegment(name string) string {
	rest := strings.TrimPrefix(name, "calls-")
	if len(rest) >= 10 && rest[4] == '-' && rest[7] == '-' {
		return rest[:10]
	}
	return ""
}

func (s *Store) indexSegmentFile(name string, sessCounts map[string]int64, sessLastTS map[string]string) error {
	path := filepath.Join(s.dir, name)
	size, err := recoverJSONLTail(path)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	s.nextSegID++
	segID := s.nextSegID
	seg := &segmentMeta{id: segID, name: name, path: path, day: extractDayFromSegment(name), size: size}
	s.segments[segID] = seg
	s.segOrder = append(s.segOrder, segID)

	r := bufio.NewReaderSize(f, 64*1024)
	var offset int64
	var lineBuf []byte
	metaArena := make([]byte, 0, 512)
	sessNames := make(map[string]string, 8)
	for {
		line, readErr := readLineInto(r, &lineBuf)
		if len(line) > 0 {
			s.indexCallLine(segID, offset, line, sessCounts, sessLastTS, sessNames, &metaArena)
			offset += int64(len(line))
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return nil
}

func readLineInto(r *bufio.Reader, scratch *[]byte) ([]byte, error) {
	frag, err := r.ReadSlice('\n')
	if err != bufio.ErrBufferFull {
		return frag, err
	}
	buf := append((*scratch)[:0], frag...)
	for err == bufio.ErrBufferFull {
		frag, err = r.ReadSlice('\n')
		buf = append(buf, frag...)
	}
	*scratch = buf
	return buf, err
}

func (s *Store) indexCallLine(segID int32, offset int64, line []byte, sessCounts map[string]int64, sessLastTS, sessNames map[string]string, metaArena *[]byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var meta entryIndexMeta
	if parseEntryIndexMeta(trimmed, &meta, metaArena) {
		s.recordIndexedMeta(segID, offset, int32(len(line)), meta, sessCounts, sessLastTS, sessNames)
		return
	}
	s.indexCallLineFallback(segID, offset, int32(len(line)), trimmed, sessCounts, sessLastTS)
}

func (s *Store) recordIndexedMeta(segID int32, offset int64, lineLen int32, meta entryIndexMeta, sessCounts map[string]int64, sessLastTS, sessNames map[string]string) {
	id := s.assignIndexedID(meta.id)
	e := makeCallIndexEntry(
		id, offset, lineLen, segID,
		s.sessIntern.internBytes(meta.sessionID),
		s.toolIntern.internBytes(meta.toolName),
		s.tgtIntern.internBytes(meta.target),
		meta.isError, meta.elevated,
	)
	s.entries = append(s.entries, e)
	if len(meta.sessionID) > 0 {
		sid := internSessionKey(sessNames, meta.sessionID)
		sessCounts[sid]++
		if string(meta.timestampUTC) > sessLastTS[sid] {
			sessLastTS[sid] = string(meta.timestampUTC)
		}
	}
}

func (s *Store) indexCallLineFallback(segID int32, offset int64, lineLen int32, trimmed []byte, sessCounts map[string]int64, sessLastTS map[string]string) {
	var rec EntryRecord
	if err := unmarshalEntryRecord(trimmed, &rec); err != nil {
		return
	}
	id := s.assignIndexedID(rec.ID)
	e := makeCallIndexEntry(
		id, offset, lineLen, segID,
		s.sessIntern.intern(rec.SessionID),
		s.toolIntern.intern(rec.ToolName),
		s.tgtIntern.intern(rec.Target),
		rec.IsError, rec.Elevated,
	)
	s.entries = append(s.entries, e)
	if rec.SessionID != "" {
		sessCounts[rec.SessionID]++
		if rec.TimestampUTC > sessLastTS[rec.SessionID] {
			sessLastTS[rec.SessionID] = rec.TimestampUTC
		}
	}
}

func (s *Store) assignIndexedID(id int64) int64 {
	if id <= 0 {
		s.nextID++
		return s.nextID
	}
	if id > s.nextID {
		s.nextID = id
	}
	return id
}

func internSessionKey(cache map[string]string, raw []byte) string {
	if s, ok := cache[string(raw)]; ok {
		return s
	}
	s := string(raw)
	cache[s] = s
	return s
}

// recoverJSONLTail validates the final line of a JSONL file and truncates any incomplete
// or corrupt trailing bytes left behind by a hard crash (SIGKILL / power loss).
func recoverJSONLTail(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if size == 0 {
		return 0, nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	validEnd, ok, err := tryTailRecoverWindow(f, size, initialTailScanSize)
	if err != nil {
		return size, err
	}
	if !ok && size > initialTailScanSize {
		validEnd, _, err = tryTailRecoverWindow(f, size, maxLineScanBytes)
		if err != nil {
			return size, err
		}
	}
	if validEnd < size {
		if err := f.Truncate(validEnd); err != nil {
			return size, err
		}
		_ = f.Sync()
		return validEnd, nil
	}
	return size, nil
}

func tryTailRecoverWindow(f *os.File, size, maxWin int64) (int64, bool, error) {
	win := min(size, maxWin)
	buf := make([]byte, win)
	start := size - win
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return size, true, err
	}
	validEnd, found := findValidTailEnd(buf, start)
	if found || start == 0 {
		return validEnd, true, nil
	}
	return start, false, nil
}

func findValidTailEnd(buf []byte, start int64) (int64, bool) {
	end := len(buf)
	for end > 0 {
		hasNL := buf[end-1] == '\n'
		lineEnd := end
		if hasNL {
			lineEnd--
		}
		prevNL := bytes.LastIndexByte(buf[:lineEnd], '\n')
		if prevNL < 0 && start > 0 {
			return start, false
		}
		line := bytes.TrimSpace(buf[prevNL+1 : lineEnd])
		if hasNL && (len(line) == 0 || json.Valid(line)) {
			return start + int64(end), true
		}
		if prevNL < 0 {
			return start, true
		}
		end = prevNL + 1
	}
	return start, true
}

// RecordCallAsync enqueues a tool execution record for batched JSONL persistence.
func (s *Store) RecordCallAsync(rec EntryRecord) {
	if s == nil {
		return
	}
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return
	}
	s.pendingWrites.Add(1)
	select {
	case s.writeCh <- asyncWriteItem{rec: rec}:
		s.closeMu.RUnlock()
		return
	default:
		s.pendingWrites.Add(-1)
		s.closeMu.RUnlock()
	}
	if _, err := s.RecordCall(rec); err != nil {
		s.reportError("record_call_fallback", err)
	}
}

// RecordCall synchronously scrubs, appends, and indexes a single tool execution record.
func (s *Store) RecordCall(rec EntryRecord) (int64, error) {
	if s == nil {
		return 0, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var single [1]EntryRecord
	single[0] = rec
	return s.appendCallBatchLocked(single[:])
}

func (s *Store) asyncWriterLoop() {
	defer close(s.writerDone)
	batch := make([]EntryRecord, 0, asyncMaxBatch)
	flushChans := make([]chan struct{}, 0, 4)

	for {
		item, ok := <-s.writeCh
		if !ok {
			s.drainAndCloseBatch(batch, flushChans)
			return
		}
		batch, flushChans = collectAsyncItem(item, batch, flushChans)
		batch, flushChans, ok = s.coalesceBatch(batch, flushChans)
		s.flushBatch(batch, flushChans)
		batch = batch[:0]
		flushChans = flushChans[:0]
		if !ok {
			return
		}
	}
}

func collectAsyncItem(item asyncWriteItem, batch []EntryRecord, flushes []chan struct{}) ([]EntryRecord, []chan struct{}) {
	if item.flush != nil {
		return batch, append(flushes, item.flush)
	}
	return append(batch, item.rec), flushes
}

func (s *Store) coalesceBatch(batch []EntryRecord, flushes []chan struct{}) ([]EntryRecord, []chan struct{}, bool) {
	if len(flushes) > 0 || len(batch) >= asyncMaxBatch {
		return batch, flushes, true
	}
	timer := time.NewTimer(asyncCoalesceWait)
	defer timer.Stop()
	for len(batch) < asyncMaxBatch {
		select {
		case next, ok := <-s.writeCh:
			if !ok {
				return batch, flushes, false
			}
			batch, flushes = collectAsyncItem(next, batch, flushes)
			if len(flushes) > 0 {
				return batch, flushes, true
			}
		case <-timer.C:
			return batch, flushes, true
		}
	}
	return batch, flushes, true
}

func (s *Store) drainAndCloseBatch(batch []EntryRecord, flushes []chan struct{}) {
	if len(batch) > 0 || len(flushes) > 0 {
		s.flushBatch(batch, flushes)
	}
}

func (s *Store) flushBatch(batch []EntryRecord, flushes []chan struct{}) {
	if len(batch) > 0 {
		s.writeMu.Lock()
		_, err := s.appendCallBatchLocked(batch)
		s.writeMu.Unlock()
		if err != nil {
			s.reportError("append_batch", err)
		}
		s.pendingWrites.Add(-int64(len(batch)))
	}
	for _, ch := range flushes {
		close(ch)
	}
}

func (s *Store) prepareEntry(rec *EntryRecord, fallbackTS string) {
	if rec.TimestampUTC == "" {
		rec.TimestampUTC = fallbackTS
	}
	if rec.SessionID == "" {
		rec.SessionID = "default"
	}
	if rec.Target == "" {
		rec.Target = "local"
	}
	if rec.Status == "" {
		if rec.IsError {
			rec.Status = "error"
		} else {
			rec.Status = "ok"
		}
	}
	maxOut := s.cfg.MaxOutputStoreBytes
	if maxOut <= 0 {
		maxOut = defaultMaxOutBytes
	}
	if len(rec.OutputText) > maxOut {
		rec.OutputText = rec.OutputText[:maxOut] + "\n...[truncated in history]"
	}
	if s.cfg.RedactSecrets && s.scrubFn != nil {
		rec.ArgumentsJSON = s.scrubFn(rec.ArgumentsJSON)
		rec.OutputText = s.scrubFn(rec.OutputText)
	}
}

func (s *Store) appendCallBatchLocked(recs []EntryRecord) (int64, error) {
	var lastID, errDelta, elevDelta, addedBytes int64
	s.pendingItems = s.pendingItems[:0]
	batchTS := time.Now().UTC().Format(time.RFC3339Nano)

	for i := range recs {
		rec := recs[i]
		s.prepareEntry(&rec, batchTS)
		day := dayFromTimestamp(rec.TimestampUTC)
		if err := s.ensureActiveSegmentLocked(day); err != nil {
			return lastID, err
		}
		s.nextID++
		rec.ID = s.nextID

		s.encodeBuf = appendEntryRecordJSON(s.encodeBuf[:0], rec)
		offset := s.activeSize
		n, err := s.activeBW.Write(s.encodeBuf)
		if err != nil {
			return lastID, err
		}
		s.activeSize += int64(n)
		addedBytes += int64(n)
		lastID = rec.ID
		s.pendingItems = append(s.pendingItems, pendingIndexItem{
			id: rec.ID, offset: offset, length: int32(n), segID: s.activeSegID,
			sess: rec.SessionID, tool: rec.ToolName, target: rec.Target, ts: rec.TimestampUTC,
			isError: rec.IsError, elevated: rec.Elevated,
		})
		if rec.IsError {
			errDelta++
		}
		if rec.Elevated {
			elevDelta++
		}
	}

	if s.activeBW != nil {
		if err := s.activeBW.Flush(); err != nil {
			return lastID, err
		}
	}
	s.commitPendingIndexLocked(errDelta, elevDelta, addedBytes)
	s.inserts += int64(len(recs))
	if s.inserts >= pruneEveryNInserts {
		s.inserts = 0
		if s.pruneLocked() {
			s.refreshCounters()
		}
	}
	return lastID, nil
}

func (s *Store) commitPendingIndexLocked(errDelta, elevDelta, addedBytes int64) {
	var newSessions []SessionRecord
	s.idxMu.Lock()
	if seg := s.segments[s.activeSegID]; seg != nil {
		seg.size = s.activeSize
	}
	for i := range s.pendingItems {
		p := &s.pendingItems[i]
		s.entries = append(s.entries, makeCallIndexEntry(
			p.id, p.offset, p.length, p.segID,
			s.sessIntern.intern(p.sess),
			s.toolIntern.intern(p.tool),
			s.tgtIntern.intern(p.target),
			p.isError, p.elevated,
		))
		sess, ok := s.sessions[p.sess]
		if !ok {
			sess = &SessionRecord{SessionID: p.sess, CreatedAt: p.ts, LastSeenAt: p.ts, CallCount: 1}
			s.sessions[p.sess] = sess
			newSessions = append(newSessions, *sess)
		} else {
			sess.CallCount++
			sess.LastSeenAt = p.ts
			s.dirtySess[p.sess] = struct{}{}
		}
	}
	totalSess := int64(len(s.sessions))
	totalEnt := int64(len(s.entries))
	s.idxMu.Unlock()

	s.totalSessions.Store(totalSess)
	s.totalEntries.Store(totalEnt)
	if errDelta > 0 {
		s.errorEntries.Add(errDelta)
	}
	if elevDelta > 0 {
		s.elevatedCount.Add(elevDelta)
	}
	s.totalBytes.Add(addedBytes)
	for _, sr := range newSessions {
		_ = s.appendSessionLineLocked(sr)
	}
	s.sessDirtyCnt += len(s.pendingItems)
	if s.sessDirtyCnt >= sessionFlushEveryN {
		s.sessDirtyCnt = 0
		s.flushDirtySessionsLocked()
	}
}

func (s *Store) flushDirtySessionsLocked() {
	if len(s.dirtySess) == 0 {
		return
	}
	s.idxMu.RLock()
	recs := make([]SessionRecord, 0, len(s.dirtySess))
	for sid := range s.dirtySess {
		if sess, ok := s.sessions[sid]; ok {
			recs = append(recs, *sess)
		}
	}
	s.idxMu.RUnlock()
	clear(s.dirtySess)
	for _, sr := range recs {
		_ = s.appendSessionLineLocked(sr)
	}
}

func (s *Store) ensureActiveSegmentLocked(day string) error {
	if s.activeFile != nil && s.activeDay == day && s.activeSize < maxSegmentBytes {
		return nil
	}
	if s.activeBW != nil {
		_ = s.activeBW.Flush()
	}
	if s.activeFile != nil {
		_ = s.activeFile.Sync()
		_ = s.activeFile.Close()
		s.activeFile = nil
		s.activeBW = nil
	}
	seg := s.findOrCreateSegmentLocked(day)
	f, err := os.OpenFile(seg.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_ = os.Chmod(seg.path, 0o600)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	seg.size = info.Size()
	s.activeFile = f
	s.activeBW = bufio.NewWriterSize(f, 32*1024)
	s.activeSegID = seg.id
	s.activeDay = day
	s.activeSize = seg.size
	return nil
}

func (s *Store) findOrCreateSegmentLocked(day string) *segmentMeta {
	s.idxMu.Lock()
	defer s.idxMu.Unlock()

	for i := len(s.segOrder) - 1; i >= 0; i-- {
		seg := s.segments[s.segOrder[i]]
		if seg != nil && seg.day == day && seg.size < maxSegmentBytes {
			return seg
		}
	}
	name := s.nextSegmentNameLocked(day)
	s.nextSegID++
	seg := &segmentMeta{
		id:   s.nextSegID,
		name: name,
		path: filepath.Join(s.dir, name),
		day:  day,
	}
	s.segments[seg.id] = seg
	s.segOrder = append(s.segOrder, seg.id)
	s.segmentCount.Store(int64(len(s.segOrder)))
	return seg
}

func (s *Store) nextSegmentNameLocked(day string) string {
	base := "calls-" + day + ".jsonl"
	if !s.segmentNameExistsLocked(base) {
		return base
	}
	for seq := 1; ; seq++ {
		cand := fmt.Sprintf("calls-%s-%03d.jsonl", day, seq)
		if !s.segmentNameExistsLocked(cand) {
			return cand
		}
	}
}

func (s *Store) segmentNameExistsLocked(name string) bool {
	for _, seg := range s.segments {
		if seg != nil && seg.name == name {
			return true
		}
	}
	return false
}

func (s *Store) pruneLocked() bool {
	p1 := s.pruneByRetentionDaysLocked()
	p2 := s.pruneByMaxEntriesLocked()
	return p1 || p2
}

func (s *Store) pruneByRetentionDaysLocked() bool {
	if s.cfg.RetentionDays <= 0 {
		return false
	}
	cutoffDay := time.Now().UTC().AddDate(0, 0, -s.cfg.RetentionDays).Format("2006-01-02")
	var dropIDs []int32
	s.idxMu.RLock()
	for _, segID := range s.segOrder {
		if segID == s.activeSegID {
			continue
		}
		seg := s.segments[segID]
		if seg != nil && seg.day != "" && seg.day < cutoffDay {
			dropIDs = append(dropIDs, segID)
		}
	}
	s.idxMu.RUnlock()
	if len(dropIDs) > 0 {
		s.dropSegmentsLocked(dropIDs)
		return true
	}
	return false
}

func (s *Store) pruneByMaxEntriesLocked() bool {
	if s.cfg.MaxEntries <= 0 {
		return false
	}
	s.idxMu.RLock()
	total := len(s.entries)
	segCount := len(s.segOrder)
	s.idxMu.RUnlock()
	if total <= s.cfg.MaxEntries || segCount <= 1 {
		return false
	}
	excess := total - s.cfg.MaxEntries
	var dropIDs []int32
	s.idxMu.RLock()
	counts := make(map[int32]int, len(s.segOrder))
	for _, e := range s.entries {
		counts[e.segID]++
	}
	for _, segID := range s.segOrder {
		if segID == s.activeSegID || excess <= 0 {
			break
		}
		dropIDs = append(dropIDs, segID)
		excess -= counts[segID]
	}
	s.idxMu.RUnlock()
	if len(dropIDs) > 0 {
		s.dropSegmentsLocked(dropIDs)
		return true
	}
	return false
}

func (s *Store) dropSegmentsLocked(dropIDs []int32) {
	dropSet := make(map[int32]struct{}, len(dropIDs))
	for _, id := range dropIDs {
		dropSet[id] = struct{}{}
	}
	var dropped []*segmentMeta
	s.idxMu.Lock()
	for _, id := range dropIDs {
		if seg := s.segments[id]; seg != nil {
			dropped = append(dropped, seg)
			delete(s.segments, id)
		}
	}
	s.segOrder = slices.DeleteFunc(s.segOrder, func(id int32) bool {
		_, ok := dropSet[id]
		return ok
	})
	s.entries = slices.DeleteFunc(s.entries, func(e callIndexEntry) bool {
		_, ok := dropSet[e.segID]
		return ok
	})
	s.idxMu.Unlock()
	for _, seg := range dropped {
		seg.closeRead()
		_ = os.Remove(seg.path)
	}
}

func (s *Store) refreshCounters() {
	var errCount, elevCount, segBytes int64
	s.idxMu.RLock()
	totalEnt := int64(len(s.entries))
	for i := range s.entries {
		lf := s.entries[i].lenFlags
		if lf&entryFlagError != 0 {
			errCount++
		}
		if lf&entryFlagElevated != 0 {
			elevCount++
		}
	}
	for _, seg := range s.segments {
		if seg != nil {
			segBytes += seg.size
		}
	}
	segCnt := int64(len(s.segOrder))
	sessCnt := int64(len(s.sessions))
	inboxCnt := int64(len(s.inbox))
	s.idxMu.RUnlock()

	for _, extra := range []string{"sessions.jsonl", "inbox.jsonl"} {
		if info, err := os.Stat(filepath.Join(s.dir, extra)); err == nil {
			segBytes += info.Size()
		}
	}
	s.totalEntries.Store(totalEnt)
	s.errorEntries.Store(errCount)
	s.elevatedCount.Store(elevCount)
	s.totalSessions.Store(sessCnt)
	s.inboxMessages.Store(inboxCnt)
	s.segmentCount.Store(segCnt)
	s.totalBytes.Store(segBytes)
}

func dayFromTimestamp(ts string) string {
	if len(ts) >= 10 && ts[4] == '-' && ts[7] == '-' {
		return ts[:10]
	}
	return time.Now().UTC().Format("2006-01-02")
}

func marshalCompactJSONLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultQueryLimit
	}
	if limit > maxQueryLimit {
		return maxQueryLimit
	}
	return limit
}

// SanitizeFTS normalizes whitespace in a search query (kept for API compatibility).
func SanitizeFTS(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	return strings.Join(fields, " ")
}

// ParseLimit parses a positive integer string or returns def.
func ParseLimit(raw string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return def
	}
	return v
}
