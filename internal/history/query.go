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
	"regexp"
	"slices"
	"strings"
	"sync"
)

const (
	snippetContextBefore = 48
	snippetMaxChars      = 240
	searchScanLimit      = 25_000
	windowBufSize        = 256 * 1024
)

var windowBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, windowBufSize)
		return &b
	},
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

// RecentFiltered lists recent entries newest-first using the in-memory index and windowed pread.
func (s *Store) RecentFiltered(sessionID, toolName, target string, errorsOnly bool, limit int) ([]EntrySummary, error) {
	if s == nil {
		return []EntrySummary{}, nil
	}
	s.Flush()
	limit = clampLimit(limit)
	candidates, segPaths := s.collectRecentCandidates(sessionID, toolName, target, errorsOnly, limit)
	if len(candidates) == 0 {
		return []EntrySummary{}, nil
	}
	return readSummariesByIndex(candidates, segPaths), nil
}

func (s *Store) collectRecentCandidates(sessionID, toolName, target string, errorsOnly bool, limit int) ([]callIndexEntry, map[int]string) {
	sid := strings.TrimSpace(sessionID)
	tool := strings.TrimSpace(toolName)
	tgt := strings.TrimSpace(target)

	s.idxMu.RLock()
	defer s.idxMu.RUnlock()
	out := make([]callIndexEntry, 0, min(limit, len(s.entries)))
	segPaths := make(map[int]string, 4)
	for i := len(s.entries) - 1; i >= 0 && len(out) < limit; i-- {
		e := s.entries[i]
		if !indexEntryMatchesFilter(e, sid, tool, tgt, errorsOnly) {
			continue
		}
		out = append(out, e)
		if _, ok := segPaths[e.segID]; !ok {
			if seg := s.segments[e.segID]; seg != nil {
				segPaths[e.segID] = seg.path
			}
		}
	}
	return out, segPaths
}

func indexEntryMatchesFilter(e callIndexEntry, sid, tool, tgt string, errorsOnly bool) bool {
	if sid != "" && e.sessionID != sid {
		return false
	}
	if tool != "" && e.toolName != tool {
		return false
	}
	if tgt != "" && e.target != tgt {
		return false
	}
	return !errorsOnly || e.isError
}

// segmentWindowReader reads slices from JSONL segment files using a pooled 256 KiB sliding window,
// reducing thousands of reverse-chronological pread syscalls to a handful of sequential reads.
type segmentWindowReader struct {
	segPaths map[int]string
	files    map[int]*os.File
	bufPtr   *[]byte
	buf      []byte
	winSegID int
	winStart int64
	winEnd   int64
}

func newSegmentWindowReader(segPaths map[int]string) *segmentWindowReader {
	bp := windowBufPool.Get().(*[]byte)
	return &segmentWindowReader{
		segPaths: segPaths,
		files:    make(map[int]*os.File, len(segPaths)),
		bufPtr:   bp,
		buf:      *bp,
		winSegID: -1,
	}
}

func (r *segmentWindowReader) close() {
	for _, f := range r.files {
		if f != nil {
			_ = f.Close()
		}
	}
	if r.bufPtr != nil {
		windowBufPool.Put(r.bufPtr)
		r.bufPtr = nil
		r.buf = nil
	}
}

func (r *segmentWindowReader) openSeg(segID int) *os.File {
	if f, ok := r.files[segID]; ok {
		return f
	}
	p := r.segPaths[segID]
	if p == "" {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	r.files[segID] = f
	return f
}

func (r *segmentWindowReader) sliceEntry(e callIndexEntry) ([]byte, bool) {
	if e.length <= 0 {
		return nil, false
	}
	end := e.offset + int64(e.length)
	if r.winSegID == e.segID && e.offset >= r.winStart && end <= r.winEnd {
		return r.buf[e.offset-r.winStart : end-r.winStart], true
	}
	f := r.openSeg(e.segID)
	if f == nil {
		return nil, false
	}
	if int(e.length) > len(r.buf) {
		return readFullEntryAt(f, e.offset, e.length)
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

func readSummariesByIndex(entries []callIndexEntry, segPaths map[int]string) []EntrySummary {
	rdr := newSegmentWindowReader(segPaths)
	defer rdr.close()
	out := make([]EntrySummary, 0, len(entries))
	for _, e := range entries {
		raw, ok := rdr.sliceEntry(e)
		if !ok {
			continue
		}
		var rec EntryRecord
		if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
			continue
		}
		if rec.ID <= 0 {
			rec.ID = e.id
		}
		out = append(out, toEntrySummary(rec, truncateSnippet(rec.OutputText)))
	}
	return out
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
	entry, path, ok := s.lookupEntryByID(id)
	if !ok {
		return EntryRecord{}, fmt.Errorf("history entry %d not found", id)
	}
	f, err := os.Open(path)
	if err != nil {
		return EntryRecord{}, err
	}
	defer f.Close()
	buf := make([]byte, entry.length)
	if _, err := f.ReadAt(buf, entry.offset); err != nil && !errors.Is(err, io.EOF) {
		return EntryRecord{}, err
	}
	var rec EntryRecord
	if err := json.Unmarshal(bytes.TrimSpace(buf), &rec); err != nil {
		return EntryRecord{}, err
	}
	if rec.ID <= 0 {
		rec.ID = entry.id
	}
	return rec, nil
}

func (s *Store) lookupEntryByID(id int64) (callIndexEntry, string, bool) {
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
		return callIndexEntry{}, "", false
	}
	e := s.entries[idx]
	seg := s.segments[e.segID]
	if seg == nil {
		return callIndexEntry{}, "", false
	}
	return e, seg.path, true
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

func (s *Store) copyEntryWindow(endIdx int, dst []callIndexEntry) (int, map[int]string) {
	s.idxMu.RLock()
	defer s.idxMu.RUnlock()
	if endIdx > len(s.entries) {
		endIdx = len(s.entries)
	}
	startIdx := max(0, endIdx-cap(dst))
	n := endIdx - startIdx
	dst = dst[:n]
	copy(dst, s.entries[startIdx:endIdx])
	segPaths := make(map[int]string, 4)
	for i := range dst {
		if _, ok := segPaths[dst[i].segID]; !ok {
			if seg := s.segments[dst[i].segID]; seg != nil {
				segPaths[dst[i].segID] = seg.path
			}
		}
	}
	return startIdx, segPaths
}

type foldTerm struct {
	lower     []byte
	anchorIdx int
	anchor    byte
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
	ft := foldTerm{lower: lower, anchorIdx: -1}
	for i, c := range lower {
		if c < 'a' || c > 'z' {
			ft.anchorIdx = i
			ft.anchor = c
			return ft
		}
	}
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

func (m *searchMatcher) matchesRecord(rec EntryRecord) (bool, string) {
	if m == nil {
		return true, truncateSnippet(rec.OutputText)
	}
	hay := rec.ToolName + "\n" + rec.Target + "\n" + rec.ArgumentsJSON + "\n" + rec.OutputText + "\n" + rec.ErrorCode + "\n" + rec.WorkingDir
	if m.re != nil {
		if !m.re.MatchString(hay) {
			return false, ""
		}
		return true, buildHighlightedSnippet(rec, m.re, nil, m.caseSensitive)
	}
	targetHay := hay
	if !m.caseSensitive {
		targetHay = strings.ToLower(hay)
	}
	for _, term := range m.terms {
		if !strings.Contains(targetHay, term) {
			return false, ""
		}
	}
	return true, buildHighlightedSnippet(rec, nil, m.terms, m.caseSensitive)
}

func (r *segmentWindowReader) mergePaths(paths map[int]string) {
	for k, v := range paths {
		if _, ok := r.segPaths[k]; !ok {
			r.segPaths[k] = v
		}
	}
}

func (r *segmentWindowReader) windowContainsMatch(e callIndexEntry, m *searchMatcher, skipSeg *int, skipStart, skipEnd *int64) ([]byte, bool) {
	end := e.offset + int64(e.length)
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
	sid        string
	tool       string
	tgt        string
	errorsOnly bool
	limit      int
	scanned    int
	skipSeg    int
	skipStart  int64
	skipEnd    int64
	rdr        *segmentWindowReader
	matcher    *searchMatcher
	out        []EntrySummary
}

func (s *Store) scanMatchingEntries(opts SearchOptions, m *searchMatcher, limit int) []EntrySummary {
	s.idxMu.RLock()
	cursor := len(s.entries)
	s.idxMu.RUnlock()
	if cursor == 0 {
		return []EntrySummary{}
	}
	st := &scanState{
		sid: strings.TrimSpace(opts.SessionID), tool: strings.TrimSpace(opts.ToolName),
		tgt: strings.TrimSpace(opts.Target), errorsOnly: opts.ErrorsOnly,
		limit: limit, skipSeg: -1,
		rdr:     newSegmentWindowReader(make(map[int]string, 4)),
		matcher: m,
		out:     make([]EntrySummary, 0, min(limit, 32)),
	}
	defer st.rdr.close()
	batch := make([]callIndexEntry, 512)
	for cursor > 0 && len(st.out) < st.limit && st.scanned < searchScanLimit {
		startIdx, paths := s.copyEntryWindow(cursor, batch)
		st.rdr.mergePaths(paths)
		st.scanChunk(batch[:cursor-startIdx])
		cursor = startIdx
	}
	return st.out
}

func (st *scanState) scanChunk(chunk []callIndexEntry) {
	for i := len(chunk) - 1; i >= 0 && len(st.out) < st.limit && st.scanned < searchScanLimit; i-- {
		e := chunk[i]
		if !indexEntryMatchesFilter(e, st.sid, st.tool, st.tgt, st.errorsOnly) {
			continue
		}
		st.scanned++
		if sum, ok := st.matchEntry(e); ok {
			st.out = append(st.out, sum)
		}
	}
}

func (st *scanState) matchEntry(e callIndexEntry) (EntrySummary, bool) {
	raw, ok := st.rdr.windowContainsMatch(e, st.matcher, &st.skipSeg, &st.skipStart, &st.skipEnd)
	if !ok || !st.matcher.matchesRaw(raw) {
		return EntrySummary{}, false
	}
	var rec EntryRecord
	if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
		return EntrySummary{}, false
	}
	if rec.ID <= 0 {
		rec.ID = e.id
	}
	if okRec, snip := st.matcher.matchesRecord(rec); okRec {
		return toEntrySummary(rec, snip), true
	}
	return EntrySummary{}, false
}

func containsFoldTerm(hay []byte, ft foldTerm) bool {
	n := len(ft.lower)
	if n == 0 {
		return true
	}
	if len(hay) < n {
		return false
	}
	if ft.anchorIdx >= 0 {
		return containsFoldAnchored(hay, ft)
	}
	return containsFoldAlpha(hay, ft.lower)
}

func containsFoldAnchored(hay []byte, ft foldTerm) bool {
	n := len(ft.lower)
	pos := ft.anchorIdx
	maxStart := len(hay) - n
	for pos <= maxStart+ft.anchorIdx {
		rel := bytes.IndexByte(hay[pos:], ft.anchor)
		if rel < 0 {
			return false
		}
		start := pos + rel - ft.anchorIdx
		if start <= maxStart && matchFoldFull(hay[start:start+n], ft.lower) {
			return true
		}
		pos += rel + 1
	}
	return false
}

func containsFoldAlpha(hay, needleLower []byte) bool {
	n := len(needleLower)
	first := needleLower[0]
	upper := first - 32
	limit := len(hay) - n
	for i := 0; i <= limit; i++ {
		if hay[i]|0x20 == first || hay[i] == upper {
			if matchFoldFull(hay[i:i+n], needleLower) {
				return true
			}
		}
	}
	return false
}

func matchFoldFull(seg, needleLower []byte) bool {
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

func buildHighlightedSnippet(rec EntryRecord, re *regexp.Regexp, terms []string, caseSensitive bool) string {
	for _, src := range []string{rec.OutputText, rec.ArgumentsJSON, rec.ErrorCode} {
		if src == "" {
			continue
		}
		if start, end, ok := findSnippetSpan(src, re, terms, caseSensitive); ok {
			return formatSnippetWindow(src, start, end)
		}
	}
	return truncateSnippet(rec.OutputText)
}

func findSnippetSpan(src string, re *regexp.Regexp, terms []string, caseSensitive bool) (int, int, bool) {
	if re != nil {
		loc := re.FindStringIndex(src)
		if loc != nil {
			return loc[0], loc[1], true
		}
		return 0, 0, false
	}
	probe := src
	if !caseSensitive {
		probe = strings.ToLower(src)
	}
	for _, term := range terms {
		if idx := strings.Index(probe, term); idx >= 0 {
			return idx, min(len(src), idx+len(term)), true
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
func (s *Store) ExportJSONL(w io.Writer, sessionID, toolName, target string, errorsOnly bool, limit int) (int, error) {
	if s == nil {
		return 0, nil
	}
	s.Flush()
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	candidates, segPaths := s.collectRecentCandidates(sessionID, toolName, target, errorsOnly, limit)
	if len(candidates) == 0 {
		return 0, nil
	}
	rdr := newSegmentWindowReader(segPaths)
	defer rdr.close()
	bw := bufio.NewWriterSize(w, 32*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	count := 0
	for _, e := range candidates {
		raw, ok := rdr.sliceEntry(e)
		if !ok {
			continue
		}
		var rec EntryRecord
		if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
			continue
		}
		if rec.ID <= 0 {
			rec.ID = e.id
		}
		if err := enc.Encode(rec); err != nil {
			return count, err
		}
		count++
	}
	return count, bw.Flush()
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
