package termui

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"cleanrelay/internal/netinfo"

	qrcode "github.com/skip2/go-qrcode"
)

const (
	sideBySideMinWidth = 104
	minQRWidth         = 48
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// BannerData holds startup metadata rendered inside the terminal access box.
type BannerData struct {
	Version    string
	Platform   string
	Mode       string
	Project    string
	ConfigPath string
	CacheMB    int
	HistoryOn  bool
	SSHCount   int
	PublicURL  string
	NoTunnel   bool
	ShowQR     bool
	Access     netinfo.AccessInfo
	// Optional test overrides (0 = auto-detect)
	WidthOverride int
	ForceNoColor  bool
}

// ColorEnabled reports whether ANSI colors should be emitted to w.
func ColorEnabled(w io.Writer) bool {
	if _, noColor := os.LookupEnv("NO_COLOR"); noColor {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return false
	}
	return IsTTY(w)
}

// MaskToken redacts the middle of a bearer token for safe terminal display.
func MaskToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if len(tok) <= 8 {
		return "••••"
	}
	return tok[:3] + "••••" + tok[len(tok)-4:]
}

// PrintBanner renders the startup access table and optional QR code box to w.
func PrintBanner(w io.Writer, d BannerData) {
	termW := d.WidthOverride
	if termW <= 0 {
		termW = TerminalWidth(w)
	}
	color := !d.ForceNoColor && ColorEnabled(w)
	title := fmt.Sprintf("cleanRelay_Go v%s (%s)", d.Version, d.Platform)
	infoLines := buildInfoLines(d, color)

	var qrBox []string
	if d.ShowQR && d.Access.QRURL != "" && termW >= minQRWidth {
		qrBox = renderQRBoxLines(d.Access.QRURL, d.Access.LAN, color)
	}
	if tryWriteSideBySide(w, title, infoLines, qrBox, termW, color) {
		return
	}
	maxInner := max(40, termW-4)
	infoBox := buildBoxLines(title, clampLines(infoLines, maxInner), min(54, maxInner), color)
	writeBoxLines(w, infoBox)
	if len(qrBox) > 0 && visibleWidth(qrBox[0]) <= termW {
		writeBoxLines(w, qrBox)
	}
}

func tryWriteSideBySide(w io.Writer, title string, infoLines, qrBox []string, termW int, color bool) bool {
	if len(qrBox) == 0 || termW < sideBySideMinWidth {
		return false
	}
	qrW := visibleWidth(qrBox[0])
	maxInfo := max(46, termW-qrW-6)
	infoBox := buildBoxLines(title, clampLines(infoLines, maxInfo), 50, color)
	if visibleWidth(infoBox[0])+2+qrW > termW {
		return false
	}
	writeSideBySide(w, infoBox, qrBox)
	return true
}

func buildInfoLines(d BannerData, color bool) []string {
	stack := "IPv4+IPv6"
	if !d.Access.DualStack {
		stack = "Single-Stack"
	}
	scope := "Loopback (-lan for LAN+QR)"
	if d.Access.LAN {
		scope = "LAN (" + stack + ")"
	}
	lines := []string{
		fmt.Sprintf("Mode      : %s  |  Port: %d  |  %s", formatModePill(d.Mode, color), d.Access.Port, scope),
		fmt.Sprintf("Workspace : %s", d.Project),
	}
	if d.ConfigPath != "" {
		lines = append(lines, fmt.Sprintf("Config    : %s", d.ConfigPath))
	}
	lines = append(lines, fmt.Sprintf("Runtime   : %s", formatRuntimeSummary(d)))
	if d.NoTunnel {
		lines = append(lines, "Tunnel    : disabled (-no-tunnel)")
	} else if d.PublicURL != "" {
		lines = append(lines, fmt.Sprintf("Public    : %s", d.PublicURL))
	}
	lines = append(lines, "---")
	lines = appendURLRows(lines, "Local", d.Access.LocalURLs)
	lines = appendURLRows(lines, "Hostname", d.Access.HostnameURLs)
	lines = appendURLRows(lines, "LAN IPv4", d.Access.LANIPv4URLs)
	lines = appendURLRows(lines, "LAN IPv6", d.Access.LANIPv6URLs)
	return lines
}

func formatRuntimeSummary(d BannerData) string {
	parts := []string{}
	if d.CacheMB > 0 {
		parts = append(parts, fmt.Sprintf("cache=%dMB", d.CacheMB))
	}
	if d.HistoryOn {
		parts = append(parts, "history=FTS5")
	} else {
		parts = append(parts, "history=off")
	}
	parts = append(parts, fmt.Sprintf("ssh=%d", d.SSHCount))
	return strings.Join(parts, " · ")
}

func formatModePill(mode string, color bool) string {
	upper := strings.ToUpper(strings.TrimSpace(mode))
	if upper == "" {
		upper = "YOLO"
	}
	if !color {
		return "[" + upper + "]"
	}
	code := "32"
	switch upper {
	case "YOLO":
		code = "1;31"
	case "PERMISSION":
		code = "1;33"
	case "READONLY":
		code = "1;36"
	}
	return fmt.Sprintf("\x1b[%sm%s\x1b[0m", code, upper)
}

func appendURLRows(lines []string, label string, urls []string) []string {
	for i, u := range urls {
		tag := label
		if i > 0 {
			tag = ""
		}
		lines = append(lines, fmt.Sprintf("%-9s : %s", tag, u))
	}
	return lines
}

func clampLines(lines []string, maxW int) []string {
	if maxW <= 8 {
		return lines
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if l == "---" || visibleWidth(l) <= maxW {
			out[i] = l
			continue
		}
		out[i] = truncatePlain(l, maxW)
	}
	return out
}

func truncatePlain(s string, maxW int) string {
	if strings.Contains(s, "\x1b[") {
		return s
	}
	r := []rune(s)
	if len(r) <= maxW {
		return s
	}
	return string(r[:maxW-1]) + "…"
}

func visibleWidth(s string) int {
	return utf8.RuneCountInString(ansiEscapeRe.ReplaceAllString(s, ""))
}

func buildBoxLines(title string, lines []string, minWidth int, color bool) []string {
	width := max(minWidth, visibleWidth(title)+4)
	for _, l := range lines {
		if l != "---" {
			width = max(width, visibleWidth(l))
		}
	}
	border := func(s string) string {
		if !color {
			return s
		}
		return "\x1b[90m" + s + "\x1b[0m"
	}
	titleText := " " + title + " "
	tLen := visibleWidth(titleText)
	if color {
		titleText = "\x1b[1;36m" + titleText + "\x1b[0m"
	}

	out := make([]string, 0, len(lines)+2)
	out = append(out, border("╭─")+titleText+border(strings.Repeat("─", max(0, width-tLen+1))+"╮"))
	for _, l := range lines {
		if l == "---" {
			out = append(out, border("├"+strings.Repeat("─", width+2)+"┤"))
			continue
		}
		pad := max(0, width-visibleWidth(l))
		out = append(out, border("│")+" "+l+strings.Repeat(" ", pad)+" "+border("│"))
	}
	out = append(out, border("╰"+strings.Repeat("─", width+2)+"╯"))
	return out
}

func renderQRBoxLines(url string, isLAN, color bool) []string {
	qrLines, err := renderHalfBlockQR(url)
	if err != nil {
		return nil
	}
	title := "Scan WebUI QR"
	if !isLAN {
		title = "Local QR (-lan)"
	}
	all := make([]string, 0, len(qrLines)+2)
	all = append(all, qrLines...)
	all = append(all, "---", url)
	return buildBoxLines(title, all, 24, color)
}

func writeBoxLines(w io.Writer, lines []string) {
	_, _ = io.WriteString(w, "\n")
	for _, l := range lines {
		_, _ = io.WriteString(w, l+"\n")
	}
}

func writeSideBySide(w io.Writer, left, right []string) {
	leftW := visibleWidth(left[0])
	rows := max(len(left), len(right))
	_, _ = io.WriteString(w, "\n")
	for i := range rows {
		l := strings.Repeat(" ", leftW)
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			_, _ = io.WriteString(w, l+"  "+right[i]+"\n")
		} else {
			_, _ = io.WriteString(w, l+"\n")
		}
	}
}

func renderHalfBlockQR(content string) ([]string, error) {
	q, err := qrcode.New(content, qrcode.Low)
	if err != nil {
		return nil, err
	}
	q.DisableBorder = false
	bm := q.Bitmap()
	rows := make([]string, 0, (len(bm)+1)/2)
	for y := 0; y < len(bm); y += 2 {
		var sb strings.Builder
		for x := range len(bm[y]) {
			top := bm[y][x]
			bot := y+1 < len(bm) && bm[y+1][x]
			sb.WriteString(halfBlockCell(top, bot))
		}
		rows = append(rows, sb.String())
	}
	return rows, nil
}

func halfBlockCell(top, bot bool) string {
	switch {
	case !top && !bot:
		return "█"
	case !top && bot:
		return "▀"
	case top && !bot:
		return "▄"
	default:
		return " "
	}
}
