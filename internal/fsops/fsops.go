package fsops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"

	"github.com/pmezard/go-difflib/difflib"
)

const (
	maxFetchBodyBytes = 300_000
	maxFetchRedirects = 5
	defaultTreeDepth  = 4
	defaultMaxSearch  = 200
)

type ReadParams struct {
	Path     string `json:"path,omitempty"`
	Start    int    `json:"start,omitempty"`
	End      int    `json:"end,omitempty"`
	Numbered *bool  `json:"numbered,omitempty"`
	Tree     bool   `json:"tree,omitempty"`
	Depth    int    `json:"depth,omitempty"`
	Info     bool   `json:"info,omitempty"`
	DiffWith string `json:"diff_with,omitempty"`
	Refresh  bool   `json:"refresh,omitempty"`
}

type SearchParams struct {
	Query         string `json:"query"`
	Path          string `json:"path,omitempty"`
	Glob          string `json:"glob,omitempty"`
	Regex         bool   `json:"regex,omitempty"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	NamesOnly     bool   `json:"names_only,omitempty"`
	Context       int    `json:"context,omitempty"`
	MaxResults    int    `json:"max_results,omitempty"`
	Refresh       bool   `json:"refresh,omitempty"`
}

type Service struct {
	store      *config.Store
	cache      *cache.WorkspaceCache
	httpClient *http.Client
}

func NewService(store *config.Store, c *cache.WorkspaceCache) *Service {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return ssrfSafeDial(ctx, dialer, network, addr)
		},
	}
	client := &http.Client{
		Timeout:   20 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxFetchRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return errors.New("redirect to non-HTTPS URL blocked")
			}
			return nil
		},
	}
	return &Service{store: store, cache: c, httpClient: client}
}

func (s *Service) Read(ctx context.Context, p ReadParams) (string, bool, error) {
	if strings.HasPrefix(p.Path, "https://") {
		txt, err := s.FetchURL(ctx, p.Path)
		return txt, false, err
	}
	resolved, st, _, err := s.store.ResolvePathWithStat(p.Path)
	if err != nil {
		return "", false, err
	}
	return s.ReadResolved(ctx, p, resolved, st)
}

// ReadResolved reads a path that was already canonicalized and verified via Store.ResolvePathWithStat.
func (s *Service) ReadResolved(ctx context.Context, p ReadParams, resolved string, st os.FileInfo) (string, bool, error) {
	if p.Info {
		txt, err := s.fileInfo(resolved)
		return txt, false, err
	}
	if p.DiffWith != "" {
		txt, err := s.diffTarget(ctx, resolved, p.DiffWith)
		return txt, false, err
	}
	if st == nil {
		var err error
		st, err = os.Stat(resolved)
		if err != nil {
			return "", false, err
		}
	}
	if st.IsDir() {
		return s.readDirectory(resolved, p)
	}
	return s.readTextFileWithStat(resolved, st, p)
}

func (s *Service) readDirectory(resolved string, p ReadParams) (string, bool, error) {
	if p.Tree {
		txt, err := s.directoryTree(resolved, p.Depth)
		return txt, false, err
	}
	return s.cache.GetDir(resolved, p.Refresh, func() (string, error) {
		return s.formatDirListing(resolved)
	})
}

func (s *Service) formatDirListing(resolved string) (string, error) {
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return "", err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		if a.IsDir() != b.IsDir() {
			if a.IsDir() {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name()))
	})
	var sb strings.Builder
	fmt.Fprintf(&sb, "DIR %s (%s)\n", s.store.RelOf(resolved), s.store.ProjectRoot())
	limit := min(len(entries), 500)
	for _, e := range entries[:limit] {
		if e.IsDir() {
			fmt.Fprintf(&sb, "  [DIR]  %s/\n", e.Name())
			continue
		}
		var sz int64
		if info, iErr := e.Info(); iErr == nil {
			sz = info.Size()
		}
		fmt.Fprintf(&sb, "  [FILE] %s (%dB)\n", e.Name(), sz)
	}
	if len(entries) > 500 {
		fmt.Fprintf(&sb, "  ... (%d more)\n", len(entries)-500)
	}
	return sb.String(), nil
}

func (s *Service) readTextFileWithStat(resolved string, st os.FileInfo, p ReadParams) (string, bool, error) {
	snap, hit, err := s.cache.GetFileWithStat(resolved, st, p.Refresh, s.store.MaxFileSizeBytes())
	if err != nil {
		return "", false, err
	}
	if snap.IsBinary {
		return "", hit, fmt.Errorf("%s is a binary file (%d bytes)", s.store.RelOf(resolved), snap.Size)
	}
	total := len(snap.Lines)
	rel := s.store.RelOf(resolved)
	if total == 0 {
		return fmt.Sprintf("FILE %s (0 lines)", rel), hit, nil
	}
	lo, hi := clampWindow(total, p.Start, p.End)
	numbered := p.Numbered == nil || *p.Numbered
	var sb strings.Builder
	sb.Grow(int(snap.Size) + (hi-lo)*9 + len(rel) + 40)
	sb.WriteString("FILE ")
	sb.WriteString(rel)
	sb.WriteString(" (lines ")
	var numBuf [20]byte
	sb.Write(strconv.AppendInt(numBuf[:0], int64(lo+1), 10))
	sb.WriteByte('-')
	sb.Write(strconv.AppendInt(numBuf[:0], int64(hi), 10))
	sb.WriteString(" of ")
	sb.Write(strconv.AppendInt(numBuf[:0], int64(total), 10))
	sb.WriteString(")\n")
	writeFormattedLines(&sb, snap.Lines[lo:hi], lo+1, numbered)
	return sb.String(), hit, nil
}

func writeFormattedLines(sb *strings.Builder, lines []string, startLine int, numbered bool) {
	var numBuf [20]byte
	for i, line := range lines {
		if numbered {
			digits := strconv.AppendInt(numBuf[:0], int64(startLine+i), 10)
			for pad := 5 - len(digits); pad > 0; pad-- {
				sb.WriteByte(' ')
			}
			sb.Write(digits)
			sb.WriteString(" | ")
		}
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
}

func (s *Service) directoryTree(resolved string, maxDepth int) (string, error) {
	if maxDepth <= 0 {
		maxDepth = defaultTreeDepth
	}
	var sb strings.Builder
	sb.WriteString(s.store.RelOf(resolved) + "\n")
	err := walkTree(&sb, resolved, "", 1, maxDepth)
	return sb.String(), err
}

func walkTree(sb *strings.Builder, dir, prefix string, depth, maxDepth int) error {
	if depth > maxDepth {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var visible []os.DirEntry
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") && !cache.SkipDirs[e.Name()] {
			visible = append(visible, e)
		}
	}
	for i, e := range visible {
		conn, next := "├── ", "│   "
		if i == len(visible)-1 {
			conn, next = "└── ", "    "
		}
		sb.WriteString(prefix + conn + e.Name() + "\n")
		if e.IsDir() {
			if err := walkTree(sb, filepath.Join(dir, e.Name()), prefix+next, depth+1, maxDepth); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) fileInfo(resolved string) (string, error) {
	st, err := os.Lstat(resolved)
	if err != nil {
		return "", err
	}
	kind := "file"
	if st.Mode()&os.ModeSymlink != 0 {
		kind = "symlink"
	} else if st.IsDir() {
		kind = "dir"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "path: %s\ntype: %s\nsize: %d\nmode: %s\nmtime: %s\n",
		s.store.RelOf(resolved), kind, st.Size(), st.Mode().String(), st.ModTime().Format(time.RFC3339))
	if kind == "symlink" {
		if tgt, rErr := os.Readlink(resolved); rErr == nil {
			fmt.Fprintf(&sb, "target: %s\n", tgt)
		}
		return sb.String(), nil
	}
	if !st.IsDir() && st.Size() <= s.store.Get().MaxFileSizeBytes {
		if snap, _, cErr := s.cache.GetFile(resolved, false, s.store.Get().MaxFileSizeBytes); cErr == nil {
			fmt.Fprintf(&sb, "sha256: %s\nlines: %d\n", snap.SHA256, len(snap.Lines))
		}
	}
	return sb.String(), nil
}

func (s *Service) diffTarget(ctx context.Context, resolvedA, diffWith string) (string, error) {
	if diffWith == "HEAD" {
		out, err := s.RunGit(ctx, "diff", "--no-ext-diff", "--", s.store.RelOf(resolvedA))
		if out == "" && err == nil {
			return "(no diff vs HEAD)", nil
		}
		return out, err
	}
	resolvedB, _, err := s.store.ResolvePath(diffWith)
	if err != nil {
		return "", err
	}
	a, _, err := s.cache.GetFile(resolvedA, false, s.store.Get().MaxFileSizeBytes)
	if err != nil {
		return "", err
	}
	b, _, err := s.cache.GetFile(resolvedB, false, s.store.Get().MaxFileSizeBytes)
	if err != nil {
		return "", err
	}
	d := UnifiedDiff(s.store.RelOf(resolvedA), s.store.RelOf(resolvedB), string(a.Raw), string(b.Raw))
	if d == "" {
		return "(files are identical)", nil
	}
	return d, nil
}

func (s *Service) Search(ctx context.Context, p SearchParams) (string, int, error) {
	if p.Query == "" {
		return "", 0, errors.New("query is required")
	}
	resolved, st, _, err := s.store.ResolvePathWithStat(p.Path)
	if err != nil {
		return "", 0, err
	}
	return s.SearchResolved(ctx, p, resolved, st)
}

// SearchResolved executes a workspace search against an already canonicalized path/stat.
func (s *Service) SearchResolved(ctx context.Context, p SearchParams, resolved string, st os.FileInfo) (string, int, error) {
	if p.Query == "" {
		return "", 0, errors.New("query is required")
	}
	files, treeHit, err := s.walkWorkspaceWithStat(resolved, st, p.Glob, p.Refresh)
	if err != nil {
		return "", 0, err
	}
	hits := 0
	if treeHit {
		hits = 1
	}
	maxRes := p.MaxResults
	if maxRes <= 0 {
		maxRes = defaultMaxSearch
	}
	if p.NamesOnly {
		return s.filterFileNames(files, p.Query, maxRes), hits, nil
	}
	matcher, err := newSearchMatcher(p.Query, p.Regex, p.CaseSensitive)
	if err != nil {
		return "", hits, err
	}
	body, fileHits := s.parallelGrep(ctx, files, matcher, p.Context, maxRes, p.Refresh)
	if body == "" {
		return "No matches.", hits + fileHits, nil
	}
	return body, hits + fileHits, nil
}

func (s *Service) walkWorkspaceWithStat(resolved string, st os.FileInfo, glob string, refresh bool) ([]string, bool, error) {
	if st == nil {
		var err error
		st, err = os.Stat(resolved)
		if err != nil {
			return nil, false, err
		}
	}
	if !st.IsDir() {
		return []string{resolved}, false, nil
	}
	all, hit, err := s.cache.GetTree(resolved, refresh, func() ([]string, error) {
		var list []string
		err := filepath.WalkDir(resolved, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return nil
			}
			if d.IsDir() {
				if p != resolved && (cache.SkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			list = append(list, p)
			if len(list) >= 8000 {
				return filepath.SkipAll
			}
			return nil
		})
		if errors.Is(err, filepath.SkipAll) {
			err = nil
		}
		return list, err
	})
	if err != nil || glob == "" {
		return all, hit, err
	}
	var filtered []string
	for _, f := range all {
		if ok, _ := filepath.Match(glob, filepath.Base(f)); ok {
			filtered = append(filtered, f)
		}
	}
	return filtered, hit, nil
}

func (s *Service) filterFileNames(files []string, query string, maxRes int) string {
	low := strings.ToLower(query)
	isGlob := strings.ContainsAny(query, "*?[")
	var out []string
	for _, f := range files {
		base := strings.ToLower(filepath.Base(f))
		matched := strings.Contains(base, low)
		if isGlob {
			matched, _ = filepath.Match(low, base)
		}
		if matched {
			out = append(out, s.store.RelOf(f))
			if len(out) >= maxRes {
				break
			}
		}
	}
	if len(out) == 0 {
		return "No matching files."
	}
	return strings.Join(out, "\n")
}

type grepFileResult struct {
	file  string
	body  string
	count int
	hit   bool
}

var fsLetterFreq = [26]uint8{
	8, 2, 4, 4, 12, 2, 2, 5, 7, 1, 1, 5, 3, 7, 8, 3, 1, 7, 7, 9, 3, 1, 2, 1, 2, 1,
}

type searchMatcher struct {
	literal     string
	literalByte []byte
	foldLower   []byte
	anchorIdx   int
	anchorLo    byte
	anchorHi    byte
	caseSens    bool
	re          *regexp.Regexp
}

func newSearchMatcher(query string, isRegex, caseSensitive bool) (searchMatcher, error) {
	if !isRegex && caseSensitive {
		return searchMatcher{literal: query, literalByte: []byte(query), caseSens: true}, nil
	}
	if !isRegex && !caseSensitive && isASCIIString(query) {
		low := []byte(strings.ToLower(query))
		idx, lo, hi := pickFoldAnchor(low)
		return searchMatcher{foldLower: low, anchorIdx: idx, anchorLo: lo, anchorHi: hi}, nil
	}
	re, err := compileRegex(query, isRegex, caseSensitive)
	if err != nil {
		return searchMatcher{}, err
	}
	return searchMatcher{re: re}, nil
}

func pickFoldAnchor(lower []byte) (int, byte, byte) {
	if len(lower) == 0 {
		return 0, 0, 0
	}
	bestIdx := 0
	bestRank := uint8(255)
	for i, c := range lower {
		if c < 'a' || c > 'z' {
			return i, c, 0
		}
		if r := fsLetterFreq[c-'a']; r < bestRank {
			bestRank = r
			bestIdx = i
		}
	}
	return bestIdx, lower[bestIdx], lower[bestIdx] - 32
}

func isASCIIString(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return len(s) > 0
}

func (m searchMatcher) mayContain(raw []byte) bool {
	if m.re != nil {
		return m.re.Match(raw)
	}
	if m.caseSens {
		return bytes.Contains(raw, m.literalByte)
	}
	return containsASCIIFoldBytesAnchored(raw, m.foldLower, m.anchorIdx, m.anchorLo, m.anchorHi)
}

func (m searchMatcher) matchLine(line string) bool {
	if m.re != nil {
		return m.re.MatchString(line)
	}
	if m.caseSens {
		return strings.Contains(line, m.literal)
	}
	return containsASCIIFoldStringAnchored(line, m.foldLower, m.anchorIdx, m.anchorLo, m.anchorHi)
}

func containsASCIIFoldBytesAnchored(hay, lowerNeedle []byte, anchor int, lo, hi byte) bool {
	nLen := len(lowerNeedle)
	if nLen == 0 || len(hay) < nLen {
		return false
	}
	if hi == 0 {
		return containsASCIIFoldBytesSingle(hay, lowerNeedle, anchor, lo)
	}
	pos := anchor
	maxPos := len(hay) - nLen + anchor
	nextLo, nextHi := -2, -2
	for pos <= maxPos {
		nextLo = nextFoldBytePos(hay, pos, nextLo, lo)
		nextHi = nextFoldBytePos(hay, pos, nextHi, hi)
		hit := minValidFoldIdx(nextLo, nextHi)
		if hit < 0 || hit > maxPos {
			return false
		}
		if matchASCIIFoldBytesAt(hay[hit-anchor:], lowerNeedle) {
			return true
		}
		pos = hit + 1
	}
	return false
}

func containsASCIIFoldBytesSingle(hay, lowerNeedle []byte, anchor int, ch byte) bool {
	nLen := len(lowerNeedle)
	limit := len(hay) - nLen
	for pos := 0; pos <= limit; {
		rel := bytes.IndexByte(hay[pos+anchor:limit+anchor+1], ch)
		if rel < 0 {
			return false
		}
		i := pos + rel
		if matchASCIIFoldBytesAt(hay[i:], lowerNeedle) {
			return true
		}
		pos = i + 1
	}
	return false
}

func nextFoldBytePos(hay []byte, pos, cur int, ch byte) int {
	if cur != -2 && (cur < 0 || cur >= pos) {
		return cur
	}
	if rel := bytes.IndexByte(hay[pos:], ch); rel >= 0 {
		return pos + rel
	}
	return -1
}

func nextFoldStrPos(hay string, pos, cur int, ch byte) int {
	if cur != -2 && (cur < 0 || cur >= pos) {
		return cur
	}
	if rel := strings.IndexByte(hay[pos:], ch); rel >= 0 {
		return pos + rel
	}
	return -1
}

func minValidFoldIdx(a, b int) int {
	if a < 0 {
		return b
	}
	if b < 0 || a < b {
		return a
	}
	return b
}

func matchASCIIFoldBytesAt(hay, lowerNeedle []byte) bool {
	for j, want := range lowerNeedle {
		b := hay[j]
		if b == want {
			continue
		}
		if b >= 'A' && b <= 'Z' && b+('a'-'A') == want {
			continue
		}
		return false
	}
	return true
}

func containsASCIIFoldStringAnchored(hay string, lowerNeedle []byte, anchor int, lo, hi byte) bool {
	nLen := len(lowerNeedle)
	if nLen == 0 || len(hay) < nLen {
		return false
	}
	if hi == 0 {
		return containsASCIIFoldStringSingle(hay, lowerNeedle, anchor, lo)
	}
	pos := anchor
	maxPos := len(hay) - nLen + anchor
	nextLo, nextHi := -2, -2
	for pos <= maxPos {
		nextLo = nextFoldStrPos(hay, pos, nextLo, lo)
		nextHi = nextFoldStrPos(hay, pos, nextHi, hi)
		hit := minValidFoldIdx(nextLo, nextHi)
		if hit < 0 || hit > maxPos {
			return false
		}
		if matchASCIIFoldStringAt(hay[hit-anchor:], lowerNeedle) {
			return true
		}
		pos = hit + 1
	}
	return false
}

func containsASCIIFoldStringSingle(hay string, lowerNeedle []byte, anchor int, ch byte) bool {
	nLen := len(lowerNeedle)
	limit := len(hay) - nLen
	for pos := 0; pos <= limit; {
		rel := strings.IndexByte(hay[pos+anchor:limit+anchor+1], ch)
		if rel < 0 {
			return false
		}
		i := pos + rel
		if matchASCIIFoldStringAt(hay[i:], lowerNeedle) {
			return true
		}
		pos = i + 1
	}
	return false
}

func matchASCIIFoldStringAt(hay string, lowerNeedle []byte) bool {
	for j, want := range lowerNeedle {
		b := hay[j]
		if b == want {
			continue
		}
		if b >= 'A' && b <= 'Z' && b+('a'-'A') == want {
			continue
		}
		return false
	}
	return true
}

func (s *Service) parallelGrep(ctx context.Context, files []string, m searchMatcher, ctxLines, maxRes int, refresh bool) (string, int) {
	maxFile := min(s.store.MaxFileSizeBytes(), int64(2*1024*1024))
	if len(files) <= 4 {
		var small [4]grepFileResult
		res := small[:len(files)]
		for i, f := range files {
			if ctx.Err() != nil {
				break
			}
			res[i] = s.grepOne(f, m, ctxLines, refresh, maxFile)
		}
		return collectGrepResults(res, maxRes)
	}
	results := make([]grepFileResult, len(files))
	s.runGrepWorkers(ctx, files, results, m, ctxLines, refresh, maxFile)
	return collectGrepResults(results, maxRes)
}

func (s *Service) runGrepWorkers(ctx context.Context, files []string, results []grepFileResult, m searchMatcher, ctxLines int, refresh bool, maxFile int64) {
	_, _, _, conc := s.store.FastLimits()
	if conc <= 0 {
		conc = 8
	}
	workers := min(conc, len(files))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= len(files) {
					return
				}
				results[idx] = s.grepOne(files[idx], m, ctxLines, refresh, maxFile)
			}
		}()
	}
	wg.Wait()
}

func collectGrepResults(results []grepFileResult, maxRes int) (string, int) {
	cacheHits, matchFiles, singleIdx, totalBytes := summarizeGrepResults(results)
	if matchFiles == 0 {
		return "", cacheHits
	}
	if matchFiles == 1 {
		r := results[singleIdx]
		if r.count <= maxRes {
			return r.body, cacheHits
		}
		return takeFirstNLines(r.body, maxRes), cacheHits
	}
	slices.SortStableFunc(results, func(a, b grepFileResult) int {
		return strings.Compare(a.file, b.file)
	})
	return joinGrepBodies(results, maxRes, totalBytes), cacheHits
}

func summarizeGrepResults(results []grepFileResult) (cacheHits, matchFiles, singleIdx, totalBytes int) {
	singleIdx = -1
	for i := range results {
		r := &results[i]
		if r.hit {
			cacheHits++
		}
		if r.count > 0 {
			matchFiles++
			singleIdx = i
			totalBytes += len(r.body) + 1
		}
	}
	return cacheHits, matchFiles, singleIdx, totalBytes
}

func joinGrepBodies(results []grepFileResult, maxRes, totalBytes int) string {
	var sb strings.Builder
	sb.Grow(totalBytes)
	emitted := 0
	for i := range results {
		r := &results[i]
		if r.count == 0 {
			continue
		}
		if emitted > 0 {
			sb.WriteByte('\n')
		}
		rem := maxRes - emitted
		if r.count <= rem {
			sb.WriteString(r.body)
			emitted += r.count
		} else {
			sb.WriteString(takeFirstNLines(r.body, rem))
			break
		}
		if emitted >= maxRes {
			break
		}
	}
	return sb.String()
}

func takeFirstNLines(body string, n int) string {
	if n <= 0 {
		return ""
	}
	pos := 0
	for range n {
		rel := strings.IndexByte(body[pos:], '\n')
		if rel < 0 {
			return body
		}
		pos += rel + 1
	}
	return body[:pos-1]
}

func (s *Service) grepOne(path string, m searchMatcher, ctxLines int, refresh bool, maxBytes int64) grepFileResult {
	raw, lines, isBin, hit, err := s.cache.PeekRaw(path, refresh, maxBytes)
	if err != nil || isBin {
		return grepFileResult{}
	}
	if !m.mayContain(raw) {
		return grepFileResult{hit: hit}
	}
	if lines == nil {
		lines = splitRawLines(string(raw))
	}
	rel := s.store.RelOf(path)
	var sb strings.Builder
	var numBuf [20]byte
	count := 0
	for i, line := range lines {
		if !m.matchLine(line) {
			continue
		}
		if ctxLines > 0 {
			count = writeContextLines(&sb, &numBuf, rel, lines, i, ctxLines, count)
		} else {
			if count > 0 {
				sb.WriteByte('\n')
			}
			writeMatchLineSep(&sb, &numBuf, rel, ':', i+1, trimLine(line, 200))
			count++
		}
		if count >= 25 {
			break
		}
	}
	return grepFileResult{file: rel, body: sb.String(), count: count, hit: hit}
}

func writeMatchLineSep(sb *strings.Builder, numBuf *[20]byte, rel string, sep byte, lineNo int, text string) {
	if sb.Cap() == 0 {
		sb.Grow(max(128, len(rel)+len(text)+16))
	}
	sb.WriteString(rel)
	sb.WriteByte(sep)
	sb.Write(strconv.AppendInt(numBuf[:0], int64(lineNo), 10))
	sb.WriteByte(sep)
	sb.WriteByte(' ')
	sb.WriteString(text)
}

func writeContextLines(sb *strings.Builder, numBuf *[20]byte, rel string, lines []string, idx, ctxLines, count int) int {
	lo := max(0, idx-ctxLines)
	hi := min(len(lines), idx+1+ctxLines)
	for j := lo; j < hi; j++ {
		if count > 0 {
			sb.WriteByte('\n')
		}
		sep := byte('-')
		if j == idx {
			sep = ':'
		}
		writeMatchLineSep(sb, numBuf, rel, sep, j+1, trimLine(lines[j], 200))
		count++
	}
	return count
}

func (s *Service) RunGit(ctx context.Context, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", args...)
	cmd.Dir = s.store.Get().ProjectRoot
	out, err := cmd.CombinedOutput()
	txt := strings.TrimSpace(string(out))
	if err != nil {
		if txt != "" {
			return "", fmt.Errorf("git %s: %s", args[0], txt)
		}
		return "", err
	}
	if txt == "" {
		return "(ok)", nil
	}
	return txt, nil
}

func (s *Service) FetchURL(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("only valid https:// URLs are permitted")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "cleanrelay/2.1")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBodyBytes))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("HTTP %d (%s)\n\n%s", resp.StatusCode, u.String(), string(body)), nil
}

func (s *Service) DetectInstructionFiles() []string {
	mc := s.store.MCPConfig()
	if !mc.AutoDiscoverFiles {
		return nil
	}
	root := s.store.ProjectRoot()
	candidates := mc.AutoDiscoverNames
	if len(candidates) == 0 {
		candidates = []string{"GEMINI.md", "CLAUDE.md", "AGENTS.md", ".cursorrules"}
	}
	var found []string
	for _, name := range candidates {
		if st, err := os.Stat(filepath.Join(root, name)); err == nil && !st.IsDir() {
			found = append(found, name)
		}
	}
	return found
}

func UnifiedDiff(oldLabel, newLabel, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	ud := difflib.UnifiedDiff{
		A:        difflib.SplitLines(oldText),
		B:        difflib.SplitLines(newText),
		FromFile: oldLabel,
		ToFile:   newLabel,
		Context:  3,
	}
	txt, err := difflib.GetUnifiedDiffString(ud)
	if err != nil {
		return ""
	}
	return txt
}

func ssrfSafeDial(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if IsBlockedIP(ip) {
			return nil, fmt.Errorf("blocked private/loopback IP %s", ip)
		}
	}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("failed to dial %s", addr)
}

var blockedIPPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

func IsBlockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, pfx := range blockedIPPrefixes {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

func compileRegex(query string, isRegex, caseSensitive bool) (*regexp.Regexp, error) {
	expr := query
	if !isRegex {
		expr = regexp.QuoteMeta(query)
	}
	if !caseSensitive {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

func clampWindow(total, start, end int) (int, int) {
	lo := 0
	if start > 1 {
		lo = start - 1
	}
	if lo >= total {
		lo = total - 1
	}
	hi := total
	if end > 0 && end < hi {
		hi = end
	}
	if hi < lo {
		hi = lo + 1
	}
	return lo, hi
}

func formatLines(lines []string, first int, numbered bool) string {
	if !numbered {
		return strings.Join(lines, "\n")
	}
	var sb strings.Builder
	for i, l := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "%5d| %s", first+i, l)
	}
	return sb.String()
}

func trimLine(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "..."
}
