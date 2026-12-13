package history

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const (
	snippetContextBefore    = 48
	snippetMaxChars         = 240
	searchScanLimit         = 25_000
	windowBufSize           = 256 * 1024
	indexWindowInspectLimit = 8192
)

var windowBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, windowBufSize)
		return &b
	},
}

// asciiLetterFreq ranks English/JSON lowercase letter rarity (lower = rarer, better SIMD anchor).
var asciiLetterFreq = [26]uint8{
	8, 2, 4, 4, 12, 2, 2, 5, 7, 1, 1, 5, 3, 7, 8, 3, 1, 7, 7, 9, 3, 1, 2, 1, 2, 1,
}

// SearchOptions specifies advanced search options for JSONL history queries.
type SearchOptions struct {
	Query         string
	SessionID     string
	ToolName      string
	Target        string
	ErrorsOnly    bool
	Regex         bool
	CaseSensitive bool
	Limit         int
}

type indexFilter struct {
	sessID     uint32
	toolID     uint16
	tgtID      uint16
	errorsOnly bool
}

func (s *Store) resolveIndexFilterLocked(sessionID, toolName, target string, errorsOnly bool) (indexFilter, bool) {
	var f indexFilter
	f.errorsOnly = errorsOnly
	if sid := strings.TrimSpace(sessionID); sid != "" {
		id, ok := s.sessIntern.lookup(sid)
		if !ok {
			return f, false
		}
		f.sessID = id
	}
	if tool := strings.TrimSpace(toolName); tool != "" {
		id, ok := s.toolIntern.lookup(tool)
		if !ok {
			return f, false
		}
		f.toolID = id
	}
	if tgt := strings.TrimSpace(target); tgt != "" {
		id, ok := s.tgtIntern.lookup(tgt)
		if !ok {
			return f, false
		}
		f.tgtID = id
	}
	return f, true
}

func (f indexFilter) isEmpty() bool {
	return f.sessID == 0 && f.toolID == 0 && f.tgtID == 0 && !f.errorsOnly
}

func indexEntryMatchesPtr(e *callIndexEntry, f indexFilter) bool {
	if f.sessID != 0 && e.sessID != f.sessID {
		return false
	}
	if f.toolID != 0 && e.toolID != f.toolID {
		return false
	}
	if f.tgtID != 0 && e.tgtID != f.tgtID {
		return false
	}
	return !f.errorsOnly || e.isError()
}

// Sessions returns known sessions ordered most-recently-seen first.
func (s *Store) Sessions(limit int) ([]SessionRecord, error) {
	if s == nil {
		return []SessionRecord{}, nil
	}
	s.Flush()
	limit = clampLimit(limit)
	s.idxMu.RLock()
	out := make([]SessionRecord, 0, len(s.sessions))
	for _, sess := range s.sessions {
		out = append(out, *sess)
	}
	s.idxMu.RUnlock()
	slices.SortFunc(out, func(a, b SessionRecord) int {
		if a.LastSeenAt != b.LastSeenAt {
			return strings.Compare(b.LastSeenAt, a.LastSeenAt)
		}
		return strings.Compare(b.SessionID, a.SessionID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Recent returns recent entries filtered by optional sessionID, toolName, and target.
func (s *Store) Recent(sessionID, toolName, target string, limit int) ([]EntrySummary, error) {
	return s.RecentFiltered(sessionID, toolName, target, false, limit)
}

// RecentFiltered lists recent entries newest-first using the pointer-free in-memory index and windowed pread.
func (s *Store) RecentFiltered(sessionID, toolName, target string, errorsOnly bool, limit int) ([]EntrySummary, error) {
	if s == nil {
		return []EntrySummary{}, nil
	}
	s.Flush()
	limit = clampLimit(limit)
	candidates, segs := s.collectRecentCandidates(sessionID, toolName, target, errorsOnly, limit)
	if len(candidates) == 0 {
		return []EntrySummary{}, nil
	}
	return readSummariesByIndex(candidates, segs), nil
}

func (s *Store) collectRecentCandidates(sessionID, toolName, target string, errorsOnly bool, limit int) ([]callIndexEntry, map[int32]*segmentMeta) {
	s.idxMu.RLock()
	defer s.idxMu.RUnlock()
	flt, ok := s.resolveIndexFilterLocked(sessionID, toolName, target, errorsOnly)
	if !ok {
		return nil, nil
	}
	entries := s.entries
	out := make([]callIndexEntry, 0, min(limit, len(entries)))
	segs := make(map[int32]*segmentMeta, 4)
	for i := len(entries) - 1; i >= 0 && len(out) < limit; i-- {
		ep := &entries[i]
		if !indexEntryMatchesPtr(ep, flt) {
			continue
		}
		out = append(out, *ep)
		if _, seen := segs[ep.segID]; !seen {
			if seg := s.segments[ep.segID]; seg != nil {
				segs[ep.segID] = seg
			}
		}
	}
	return out, segs
}

// segmentWindowReader reads slices from JSONL segment files using a pooled 256 KiB sliding window
// and persistent read-only segment file descriptors (lock-free pread64).
type segmentWindowReader struct {
	segs     map[int32]*segmentMeta
	bufPtr   *[]byte
	buf      []byte
	winSegID int32
	winStart int64
	winEnd   int64
}

func initSegmentWindowReader(r *segmentWindowReader, segs map[int32]*segmentMeta) {
	bp := windowBufPool.Get().(*[]byte)
	*r = segmentWindowReader{
		segs:     segs,
		bufPtr:   bp,
		buf:      *bp,
		winSegID: -1,
	}
}

func newSegmentWindowReader(segs map[int32]*segmentMeta) *segmentWindowReader {
	var r segmentWindowReader
	initSegmentWindowReader(&r, segs)
	return &r
}

func (r *segmentWindowReader) close() {
	if r.bufPtr != nil {
		windowBufPool.Put(r.bufPtr)
		r.bufPtr = nil
		r.buf = nil
	}
}

func (r *segmentWindowReader) sliceEntry(e callIndexEntry) ([]byte, bool) {
	n := e.length()
	if n <= 0 {
		return nil, false
	}
	end := e.offset + int64(n)
	if r.winSegID == e.segID && e.offset >= r.winStart && end <= r.winEnd {
		return r.buf[e.offset-r.winStart : end-r.winStart], true
	}
	f := r.segs[e.segID].openRead()
	if f == nil {
		return nil, false
	}
	if int(n) > len(r.buf) {
		return readFullEntryAt(f, e.offset, n)
	}
	return r.loadWindowAndSlice(f, e, end)
}

func readFullEntryAt(f *os.File, offset int64, length int32) ([]byte, bool) {
	big := make([]byte, length)
	if _, err := f.ReadAt(big, offset); err != nil && !errors.Is(err, io.EOF) {
		return nil, false
	}
	return big, true
}

func (r *segmentWindowReader) loadWindowAndSlice(f *os.File, e callIndexEntry, end int64) ([]byte, bool) {
	winStart := max(int64(0), end-int64(len(r.buf)))
	n, err := f.ReadAt(r.buf, winStart)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false
	}
	r.winSegID = e.segID
	r.winStart = winStart
	r.winEnd = winStart + int64(n)
	if e.offset < r.winStart || end > r.winEnd {
		return nil, false
	}
	return r.buf[e.offset-r.winStart : end-r.winStart], true
}

func readSummariesByIndex(entries []callIndexEntry, segs map[int32]*segmentMeta) []EntrySummary {
	rdr := newSegmentWindowReader(segs)
	defer rdr.close()
	out := make([]EntrySummary, 0, len(entries))
	for _, e := range entries {
		raw, ok := rdr.sliceEntry(e)
		if !ok {
			continue
		}
		if sum, ok := decodeEntrySummaryFast(raw, e.id); ok {
			out = append(out, sum)
		}
	}
	return out
}

func decodeEntrySummaryFast(raw []byte, fallbackID int64) (EntrySummary, bool) {
	var sum EntrySummary
	if parseSummaryFast(raw, &sum) {
		if sum.ID <= 0 {
			sum.ID = fallbackID
		}
		return sum, true
	}
	var rec EntryRecord
	if err := unmarshalEntryRecord(raw, &rec); err != nil {
		return EntrySummary{}, false
	}
	if rec.ID <= 0 {
		rec.ID = fallbackID
	}
	return toEntrySummary(rec, truncateSnippet(rec.OutputText)), true
}

// ReadEntry retrieves a full EntryRecord by ID in O(log N) via binary search + pread.
func (s *Store) ReadEntry(id int64) (EntryRecord, error) {
	if s == nil {
		return EntryRecord{}, errors.New("history store is disabled")
	}
	if id <= 0 {
		return EntryRecord{}, errors.New("invalid entry id")
	}
	s.Flush()
	entry, seg, ok := s.lookupEntryByID(id)
	if !ok {
		return EntryRecord{}, fmt.Errorf("history entry %d not found", id)
	}
	f := seg.openRead()
	if f == nil {
		return EntryRecord{}, fmt.Errorf("open history segment %s failed", seg.name)
	}
	buf := make([]byte, entry.length())
	if _, err := f.ReadAt(buf, entry.offset); err != nil && !errors.Is(err, io.EOF) {
		return EntryRecord{}, err
	}
	var rec EntryRecord
	if err := unmarshalEntryRecord(buf, &rec); err != nil {
		return EntryRecord{}, err
	}
	if rec.ID <= 0 {
		rec.ID = entry.id
	}
	return rec, nil
}

func (s *Store) lookupEntryByID(id int64) (callIndexEntry, *segmentMeta, bool) {
	s.idxMu.RLock()
	defer s.idxMu.RUnlock()
	idx, found := slices.BinarySearchFunc(s.entries, id, func(e callIndexEntry, target int64) int {
		if e.id < target {
			return -1
		}
		if e.id > target {
			return 1
		}
		return 0
	})
	if !found {
		return callIndexEntry{}, nil, false
	}
	e := s.entries[idx]
	seg := s.segments[e.segID]
	if seg == nil {
		return callIndexEntry{}, nil, false
	}
	return e, seg, true
}

// Search performs case-insensitive multi-term search across JSONL history entries.
func (s *Store) Search(rawQuery string, limit int) ([]EntrySummary, error) {
	return s.SearchFiltered(rawQuery, "", "", "", false, limit)
}

// SearchFiltered runs filtered full-text search newest-first across JSONL history segments.
func (s *Store) SearchFiltered(rawQuery, sessionID, toolName, target string, errorsOnly bool, limit int) ([]EntrySummary, error) {
	return s.SearchWithOptions(SearchOptions{
		Query:      rawQuery,
		SessionID:  sessionID,
		ToolName:   toolName,
		Target:     target,
		ErrorsOnly: errorsOnly,
		Limit:      limit,
	})
}

// SearchWithOptions supports literal multi-term or regex search with optional case sensitivity.
func (s *Store) SearchWithOptions(opts SearchOptions) ([]EntrySummary, error) {
	if s == nil {
		return []EntrySummary{}, nil
	}
	s.Flush()
	raw := strings.TrimSpace(opts.Query)
	if raw == "" {
		return s.RecentFiltered(opts.SessionID, opts.ToolName, opts.Target, opts.ErrorsOnly, opts.Limit)
	}
	matcher, err := compileSearchMatcher(raw, opts.Regex, opts.CaseSensitive)
	if err != nil {
		return nil, err
	}
	limit := clampLimit(opts.Limit)
	return s.scanMatchingEntries(opts, matcher, limit), nil
}

// collectFilteredWindow filters matching index entries directly under idxMu.RLock()
// into dst (newest-first) and returns (count, nextCursor).
func (s *Store) collectFilteredWindow(endIdx int, flt indexFilter, dst []callIndexEntry) (int, int) {
	s.idxMu.RLock()
	entries := s.entries
	if endIdx > len(entries) {
		endIdx = len(entries)
	}
	if flt.isEmpty() {
		n := min(endIdx, len(dst))
		startIdx := endIdx - n
		win := entries[startIdx:endIdx]
		for i := range n {
			dst[i] = win[n-1-i]
		}
		s.idxMu.RUnlock()
		return n, startIdx
	}
	stopIdx := max(0, endIdx-indexWindowInspectLimit)
	win := entries[stopIdx:endIdx]
	n := 0
	i := len(win) - 1
	for ; i >= 0 && n < len(dst); i-- {
		if ep := &win[i]; indexEntryMatchesPtr(ep, flt) {
			dst[n] = *ep
			n++
		}
	}
	s.idxMu.RUnlock()
	return n, stopIdx + i + 1
}

type foldTerm struct {
	lower      []byte
	anchorIdx  int
	anchorLow  byte
	anchorHigh byte // 0 when anchorLow is non-alpha (exact single-byte SIMD anchor)
}

type searchMatcher struct {
	re            *regexp.Regexp
	terms         []string
	exactBytes    [][]byte
	foldTerms     []foldTerm
	caseSensitive bool
}

func compileSearchMatcher(raw string, useRegex, caseSensitive bool) (*searchMatcher, error) {
	if useRegex {
		pat := raw
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("invalid search regex: %w", err)
		}
		return &searchMatcher{re: re, caseSensitive: caseSensitive}, nil
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil, nil
	}
	terms := make([]string, len(fields))
	exactBytes := make([][]byte, len(fields))
	foldTerms := make([]foldTerm, len(fields))
	for i, f := range fields {
		if !caseSensitive {
			f = strings.ToLower(f)
		}
		terms[i] = f
		b := []byte(f)
		exactBytes[i] = b
		foldTerms[i] = buildFoldTerm(b)
	}
	return &searchMatcher{
		terms:         terms,
		exactBytes:    exactBytes,
		foldTerms:     foldTerms,
		caseSensitive: caseSensitive,
	}, nil
}

func buildFoldTerm(lower []byte) foldTerm {
	ft := foldTerm{lower: lower}
	if len(lower) == 0 {
		return ft
	}
	bestIdx := 0
	bestRank := uint8(255)
	for i, c := range lower {
		if c < 'a' || c > 'z' {
			ft.anchorIdx = i
			ft.anchorLow = c
			ft.anchorHigh = 0
			return ft
		}
		if r := asciiLetterFreq[c-'a']; r < bestRank {
			bestRank = r
			bestIdx = i
		}
	}
	ft.anchorIdx = bestIdx
	ft.anchorLow = lower[bestIdx]
	ft.anchorHigh = lower[bestIdx] - 32
	return ft
}

func (m *searchMatcher) matchesRaw(line []byte) bool {
	if m == nil {
		return true
	}
	if m.re != nil {
		return m.re.Match(line)
	}
	if m.caseSensitive {
		for _, tb := range m.exactBytes {
			if !bytes.Contains(line, tb) {
				return false
			}
		}
		return true
	}
	for i := range m.foldTerms {
		if !containsFoldTerm(line, m.foldTerms[i]) {
			return false
		}
	}
	return true
}

func (m *searchMatcher) matchesScratch(sc *entryScratch) (bool, string) {
	if m == nil {
		return true, truncateSnippetBytes(sc.outputText)
	}
	fields := [6][]byte{sc.outputText, sc.argsJSON, sc.toolName, sc.target, sc.errorCode, sc.workingDir}
	if m.re != nil {
		if !regexMatchesAnyBytes(m.re, fields[:]) {
			return false, ""
		}
		return true, buildHighlightedSnippetBytes(sc, m)
	}
	for i := range m.terms {
		if !m.termMatchesAnyBytes(i, fields[:]) {
			return false, ""
		}
	}
	return true, buildHighlightedSnippetBytes(sc, m)
}

func regexMatchesAnyBytes(re *regexp.Regexp, fields [][]byte) bool {
	for _, b := range fields {
		if len(b) > 0 && re.Match(b) {
			return true
		}
	}
	return false
}

func (m *searchMatcher) termMatchesAnyBytes(idx int, fields [][]byte) bool {
	if m.caseSensitive {
		tb := m.exactBytes[idx]
		for _, b := range fields {
			if len(b) > 0 && bytes.Contains(b, tb) {
				return true
			}
		}
		return false
	}
	ft := m.foldTerms[idx]
	for _, b := range fields {
		if len(b) > 0 && indexFoldBytes(b, ft) >= 0 {
			return true
		}
	}
	return false
}

func (m *searchMatcher) matchesRecord(rec EntryRecord) (bool, string) {
	if m == nil {
		return true, truncateSnippet(rec.OutputText)
	}
	fields := [6]string{rec.OutputText, rec.ArgumentsJSON, rec.ToolName, rec.Target, rec.ErrorCode, rec.WorkingDir}
	if m.re != nil {
		if !regexMatchesAny(m.re, fields[:]) {
			return false, ""
		}
		return true, buildHighlightedSnippet(rec, m)
	}
	for i := range m.terms {
		if !m.termMatchesAny(i, fields[:]) {
			return false, ""
		}
	}
	return true, buildHighlightedSnippet(rec, m)
}

func regexMatchesAny(re *regexp.Regexp, fields []string) bool {
	for _, s := range fields {
		if s != "" && re.MatchString(s) {
			return true
		}
	}
	return false
}

func (m *searchMatcher) termMatchesAny(idx int, fields []string) bool {
	if m.caseSensitive {
		term := m.terms[idx]
		for _, s := range fields {
			if s != "" && strings.Contains(s, term) {
				return true
			}
		}
		return false
	}
	ft := m.foldTerms[idx]
	for _, s := range fields {
		if s != "" && indexFoldString(s, ft) >= 0 {
			return true
		}
	}
	return false
}

func (r *segmentWindowReader) windowContainsMatch(e callIndexEntry, m *searchMatcher, skipSeg *int32, skipStart, skipEnd *int64) ([]byte, bool) {
	end := e.offset + int64(e.length())
	if *skipSeg == e.segID && e.offset >= *skipStart && end <= *skipEnd {
		return nil, false
	}
	prevSeg, prevStart, prevEnd := r.winSegID, r.winStart, r.winEnd
	raw, ok := r.sliceEntry(e)
	if !ok {
		return nil, false
	}
	if r.winSegID != prevSeg || r.winStart != prevStart || r.winEnd != prevEnd {
		winLen := int(r.winEnd - r.winStart)
		if winLen > 0 && !m.matchesRaw(r.buf[:winLen]) {
			*skipSeg = r.winSegID
			*skipStart = r.winStart
			*skipEnd = r.winEnd
			return nil, false
		}
	}
	return raw, true
}

type scanState struct {
	flt       indexFilter
	limit     int
	scanned   int
	skipSeg   int32
	skipStart int64
	skipEnd   int64
	rdr       segmentWindowReader
	matcher   *searchMatcher
	sc        *entryScratch
	lastSess  string
	out       []EntrySummary
}

func (s *Store) scanMatchingEntries(opts SearchOptions, m *searchMatcher, limit int) []EntrySummary {
	s.idxMu.RLock()
	cursor := len(s.entries)
	flt, ok := s.resolveIndexFilterLocked(opts.SessionID, opts.ToolName, opts.Target, opts.ErrorsOnly)
	var segs map[int32]*segmentMeta
	if ok && cursor > 0 {
		segs = make(map[int32]*segmentMeta, len(s.segments))
		for id, seg := range s.segments {
			segs[id] = seg
		}
	}
	s.idxMu.RUnlock()
	if !ok || cursor == 0 {
		return []EntrySummary{}
	}
	st := scanState{
		flt:     flt,
		limit:   limit,
		skipSeg: -1,
		matcher: m,
		sc:      getEntryScratch(),
		out:     make([]EntrySummary, 0, min(limit, 32)),
	}
	initSegmentWindowReader(&st.rdr, segs)
	defer st.rdr.close()
	defer putEntryScratch(st.sc)
	var batch [256]callIndexEntry
	for cursor > 0 && len(st.out) < st.limit && st.scanned < searchScanLimit {
		n, nextCursor := s.collectFilteredWindow(cursor, flt, batch[:])
		if n > 0 {
			st.scanChunk(batch[:n])
		}
		cursor = nextCursor
	}
	return st.out
}

func (st *scanState) scanChunk(chunk []callIndexEntry) {
	for i := 0; i < len(chunk) && len(st.out) < st.limit && st.scanned < searchScanLimit; i++ {
		st.scanned++
		if sum, ok := st.matchEntry(chunk[i]); ok {
			st.out = append(st.out, sum)
		}
	}
}

func (st *scanState) matchEntry(e callIndexEntry) (EntrySummary, bool) {
	raw, ok := st.rdr.windowContainsMatch(e, st.matcher, &st.skipSeg, &st.skipStart, &st.skipEnd)
	if !ok || !st.matcher.matchesRaw(raw) {
		return EntrySummary{}, false
	}
	if parseEntryScratch(raw, st.sc) {
		if okRec, snip := st.matcher.matchesScratch(st.sc); okRec {
			return st.scratchToSummary(st.sc, e.id, snip), true
		}
		return EntrySummary{}, false
	}
	return st.matchEntryFallback(raw, e.id)
}

func (st *scanState) matchEntryFallback(raw []byte, fallbackID int64) (EntrySummary, bool) {
	var rec EntryRecord
	if err := unmarshalEntryRecord(raw, &rec); err != nil {
		return EntrySummary{}, false
	}
	if rec.ID <= 0 {
		rec.ID = fallbackID
	}
	if okRec, snip := st.matcher.matchesRecord(rec); okRec {
		return toEntrySummary(rec, snip), true
	}
	return EntrySummary{}, false
}

func (st *scanState) internSess(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if string(b) == st.lastSess {
		return st.lastSess
	}
	s := bytesToInternedString(b)
	st.lastSess = s
	return s
}

func (st *scanState) scratchToSummary(sc *entryScratch, fallbackID int64, snippet string) EntrySummary {
	id := sc.id
	if id <= 0 {
		id = fallbackID
	}
	return EntrySummary{
		ID:            id,
		SessionID:     st.internSess(sc.sessionID),
		TimestampUTC:  string(sc.timestampUTC),
		ToolName:      bytesToInternedString(sc.toolName),
		Target:        bytesToInternedString(sc.target),
		ArgumentsJSON: string(sc.argsJSON),
		Snippet:       snippet,
		IsError:       sc.isError,
		DurationMs:    sc.durationMs,
		Elevated:      sc.elevated,
		Status:        bytesToInternedString(sc.status),
		Decision:      bytesToInternedString(sc.decision),
		ErrorCode:     bytesToInternedString(sc.errorCode),
		WorkingDir:    string(sc.workingDir),
		CacheHit:      sc.cacheHit,
	}
}

func containsFoldTerm(hay []byte, ft foldTerm) bool {
	return indexFoldBytes(hay, ft) >= 0
}

func indexFoldBytes(hay []byte, ft foldTerm) int {
	n := len(ft.lower)
	if n == 0 {
		return 0
	}
	if len(hay) < n {
		return -1
	}
	if ft.anchorHigh == 0 {
		return indexFoldSingleAnchorBytes(hay, ft)
	}
	return indexFoldDualAnchorBytes(hay, ft)
}

func indexFoldSingleAnchorBytes(hay []byte, ft foldTerm) int {
	n := len(ft.lower)
	pos := ft.anchorIdx
	maxPos := len(hay) - n + ft.anchorIdx
	for pos <= maxPos {
		rel := bytes.IndexByte(hay[pos:], ft.anchorLow)
		if rel < 0 {
			return -1
		}
		start := pos + rel - ft.anchorIdx
		if start+n <= len(hay) && matchFoldFullBytes(hay[start:start+n], ft.lower) {
			return start
		}
		pos += rel + 1
	}
	return -1
}

func nextBytePos(hay []byte, pos, cur int, ch byte) int {
	if cur != -2 && (cur < 0 || cur >= pos) {
		return cur
	}
	if rel := bytes.IndexByte(hay[pos:], ch); rel >= 0 {
		return pos + rel
	}
	return -1
}

func nextStrPos(hay string, pos, cur int, ch byte) int {
	if cur != -2 && (cur < 0 || cur >= pos) {
		return cur
	}
	if rel := strings.IndexByte(hay[pos:], ch); rel >= 0 {
		return pos + rel
	}
	return -1
}

// indexFoldDualAnchorBytes uses stdlib AVX2/NEON bytes.IndexByte on both cases of the rarest letter.
func indexFoldDualAnchorBytes(hay []byte, ft foldTerm) int {
	n := len(ft.lower)
	pos := ft.anchorIdx
	maxPos := len(hay) - n + ft.anchorIdx
	nextLo, nextHi := -2, -2
	for pos <= maxPos {
		nextLo = nextBytePos(hay, pos, nextLo, ft.anchorLow)
		nextHi = nextBytePos(hay, pos, nextHi, ft.anchorHigh)
		hit := minValidIdx(nextLo, nextHi)
		if hit < 0 || hit > maxPos {
			return -1
		}
		start := hit - ft.anchorIdx
		if matchFoldFullBytes(hay[start:start+n], ft.lower) {
			return start
		}
		pos = hit + 1
	}
	return -1
}

func indexFoldString(hay string, ft foldTerm) int {
	n := len(ft.lower)
	if n == 0 {
		return 0
	}
	if len(hay) < n {
		return -1
	}
	if ft.anchorHigh == 0 {
		return indexFoldSingleAnchorString(hay, ft)
	}
	return indexFoldDualAnchorString(hay, ft)
}

func indexFoldSingleAnchorString(hay string, ft foldTerm) int {
	n := len(ft.lower)
	pos := ft.anchorIdx
	maxPos := len(hay) - n + ft.anchorIdx
	for pos <= maxPos {
		rel := strings.IndexByte(hay[pos:], ft.anchorLow)
		if rel < 0 {
			return -1
		}
		start := pos + rel - ft.anchorIdx
		if start+n <= len(hay) && matchFoldFullString(hay[start:start+n], ft.lower) {
			return start
		}
		pos += rel + 1
	}
	return -1
}

func indexFoldDualAnchorString(hay string, ft foldTerm) int {
	n := len(ft.lower)
	pos := ft.anchorIdx
	maxPos := len(hay) - n + ft.anchorIdx
	nextLo, nextHi := -2, -2
	for pos <= maxPos {
		nextLo = nextStrPos(hay, pos, nextLo, ft.anchorLow)
		nextHi = nextStrPos(hay, pos, nextHi, ft.anchorHigh)
		hit := minValidIdx(nextLo, nextHi)
		if hit < 0 || hit > maxPos {
			return -1
		}
		start := hit - ft.anchorIdx
		if matchFoldFullString(hay[start:start+n], ft.lower) {
			return start
		}
		pos = hit + 1
	}
	return -1
}

func minValidIdx(a, b int) int {
	if a < 0 {
		return b
	}
	if b < 0 || a < b {
		return a
	}
	return b
}

func matchFoldFullBytes(seg, needleLower []byte) bool {
	for j := range needleLower {
		c := seg[j]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if c != needleLower[j] {
			return false
		}
	}
	return true
}

func matchFoldFullString(seg string, needleLower []byte) bool {
	for j := range needleLower {
		c := seg[j]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if c != needleLower[j] {
			return false
		}
	}
	return true
}

func buildHighlightedSnippetBytes(sc *entryScratch, m *searchMatcher) string {
	for _, src := range [3][]byte{sc.outputText, sc.argsJSON, sc.errorCode} {
		if len(src) == 0 {
			continue
		}
		if start, end, ok := findSnippetSpanBytes(src, m); ok {
			return formatSnippetWindowBytes(src, start, end)
		}
	}
	return truncateSnippetBytes(sc.outputText)
}

func findSnippetSpanBytes(src []byte, m *searchMatcher) (int, int, bool) {
	if m.re != nil {
		if loc := m.re.FindIndex(src); loc != nil {
			return loc[0], loc[1], true
		}
		return 0, 0, false
	}
	if m.caseSensitive {
		for _, tb := range m.exactBytes {
			if idx := bytes.Index(src, tb); idx >= 0 {
				return idx, min(len(src), idx+len(tb)), true
			}
		}
		return 0, 0, false
	}
	for i := range m.foldTerms {
		if idx := indexFoldBytes(src, m.foldTerms[i]); idx >= 0 {
			return idx, min(len(src), idx+len(m.foldTerms[i].lower)), true
		}
	}
	return 0, 0, false
}

func formatSnippetWindowBytes(src []byte, start, end int) string {
	winStart := max(0, start-snippetContextBefore)
	winEnd := min(len(src), max(end+snippetContextBefore, winStart+snippetMaxChars))
	var buf [snippetMaxChars + snippetContextBefore*2 + 64]byte
	b := buf[:0]
	if winStart > 0 {
		b = append(b, "..."...)
	}
	b = append(b, src[winStart:start]...)
	b = append(b, '[')
	b = append(b, src[start:end]...)
	b = append(b, ']')
	b = append(b, src[end:winEnd]...)
	if winEnd < len(src) {
		b = append(b, "..."...)
	}
	return string(b)
}

func truncateSnippetBytes(out []byte) string {
	if len(out) <= snippetMaxChars {
		return string(out)
	}
	var buf [snippetMaxChars + 3]byte
	copy(buf[:snippetMaxChars], out[:snippetMaxChars])
	copy(buf[snippetMaxChars:], "...")
	return string(buf[:])
}

func buildHighlightedSnippet(rec EntryRecord, m *searchMatcher) string {
	for _, src := range [3]string{rec.OutputText, rec.ArgumentsJSON, rec.ErrorCode} {
		if src == "" {
			continue
		}
		if start, end, ok := findSnippetSpan(src, m); ok {
			return formatSnippetWindow(src, start, end)
		}
	}
	return truncateSnippet(rec.OutputText)
}

func findSnippetSpan(src string, m *searchMatcher) (int, int, bool) {
	if m.re != nil {
		if loc := m.re.FindStringIndex(src); loc != nil {
			return loc[0], loc[1], true
		}
		return 0, 0, false
	}
	if m.caseSensitive {
		for _, term := range m.terms {
			if idx := strings.Index(src, term); idx >= 0 {
				return idx, min(len(src), idx+len(term)), true
			}
		}
		return 0, 0, false
	}
	for i := range m.foldTerms {
		if idx := indexFoldString(src, m.foldTerms[i]); idx >= 0 {
			return idx, min(len(src), idx+len(m.foldTerms[i].lower)), true
		}
	}
	return 0, 0, false
}

func formatSnippetWindow(src string, start, end int) string {
	winStart := max(0, start-snippetContextBefore)
	winEnd := min(len(src), max(end+snippetContextBefore, winStart+snippetMaxChars))
	prefix := ""
	suffix := ""
	if winStart > 0 {
		prefix = "..."
	}
	if winEnd < len(src) {
		suffix = "..."
	}
	return prefix + src[winStart:start] + "[" + src[start:end] + "]" + src[end:winEnd] + suffix
}

func truncateSnippet(out string) string {
	if len(out) <= snippetMaxChars {
		return out
	}
	return out[:snippetMaxChars] + "..."
}

func toEntrySummary(rec EntryRecord, snippet string) EntrySummary {
	return EntrySummary{
		ID:            rec.ID,
		SessionID:     rec.SessionID,
		TimestampUTC:  rec.TimestampUTC,
		ToolName:      rec.ToolName,
		Target:        rec.Target,
		ArgumentsJSON: rec.ArgumentsJSON,
		Snippet:       snippet,
		IsError:       rec.IsError,
		DurationMs:    rec.DurationMs,
		Elevated:      rec.Elevated,
		Status:        rec.Status,
		Decision:      rec.Decision,
		ErrorCode:     rec.ErrorCode,
		WorkingDir:    rec.WorkingDir,
		CacheHit:      rec.CacheHit,
	}
}

// ExportJSONL streams full filtered history records as newline-delimited JSON.
// Validated compact JSONL lines are streamed directly without decoding or reflection re-encoding.
func (s *Store) ExportJSONL(w io.Writer, sessionID, toolName, target string, errorsOnly bool, limit int) (int, error) {
	if s == nil {
		return 0, nil
	}
	s.Flush()
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	candidates, segs := s.collectRecentCandidates(sessionID, toolName, target, errorsOnly, limit)
	if len(candidates) == 0 {
		return 0, nil
	}
	rdr := newSegmentWindowReader(segs)
	defer rdr.close()
	bw := bufio.NewWriterSize(w, 32*1024)
	var encBuf []byte
	count := 0
	for _, e := range candidates {
		raw, ok := rdr.sliceEntry(e)
		if !ok {
			continue
		}
		written, err := writeExportEntry(bw, raw, e.id, &encBuf)
		if err != nil {
			return count, err
		}
		if written {
			count++
		}
	}
	return count, bw.Flush()
}

func writeExportEntry(bw *bufio.Writer, raw []byte, fallbackID int64, encBuf *[]byte) (bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if validateExportableLine(trimmed) {
		if _, err := bw.Write(trimmed); err != nil {
			return false, err
		}
		return true, bw.WriteByte('\n')
	}
	var rec EntryRecord
	if err := unmarshalEntryRecord(trimmed, &rec); err != nil {
		return false, nil
	}
	if rec.ID <= 0 {
		rec.ID = fallbackID
	}
	*encBuf = appendEntryRecordJSON((*encBuf)[:0], rec)
	_, err := bw.Write(*encBuf)
	return err == nil, err
}

// SegmentPaths returns the absolute paths of all JSONL call segment files (for grep/rg discovery).
func (s *Store) SegmentPaths() []string {
	if s == nil {
		return nil
	}
	s.idxMu.RLock()
	defer s.idxMu.RUnlock()
	out := make([]string, 0, len(s.segOrder))
	for _, id := range s.segOrder {
		if seg := s.segments[id]; seg != nil {
			out = append(out, filepath.Clean(seg.path))
		}
	}
	return out
}
