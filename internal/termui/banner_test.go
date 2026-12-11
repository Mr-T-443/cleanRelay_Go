package termui

import (
	"bytes"
	"strings"
	"testing"

	"cleanrelay/internal/netinfo"
)

func sampleBannerData() BannerData {
	return BannerData{
		Version:    "4.0.0",
		Platform:   "linux/amd64",
		Mode:       "yolo",
		Project:    "/home/shuhaib/cleanRelay_Go",
		ConfigPath: "/home/shuhaib/.cleanrelay/config.ini",
		CacheMB:    64,
		HistoryOn:  true,
		SSHCount:   2,
		ShowQR:     true,
		Access: netinfo.AccessInfo{
			Port:      9494,
			LAN:       true,
			DualStack: true,
			LocalURLs: []string{"http://127.0.0.1:9494/"},
			LANIPv4URLs: []string{"http://192.168.1.50:9494/"},
			QRURL:     "http://192.168.1.50:9494/",
		},
	}
}

func TestBannerWideSideBySideAndNoColor(t *testing.T) {
	var buf bytes.Buffer
	d := sampleBannerData()
	d.WidthOverride = 130
	d.ForceNoColor = true
	PrintBanner(&buf, d)
	out := buf.String()
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("expected no ANSI escapes when ForceNoColor=true")
	}
	// First box line should contain both the main banner title and QR title side-by-side
	if !strings.Contains(out, "cleanRelay_Go v4.0.0") || !strings.Contains(out, "Scan WebUI QR") {
		t.Fatalf("missing expected banner headers:\n%s", out)
	}
	firstLine := strings.Split(strings.TrimLeft(out, "\n"), "\n")[0]
	if !strings.Contains(firstLine, "cleanRelay_Go v4.0.0") || !strings.Contains(firstLine, "Scan WebUI QR") {
		t.Fatalf("expected side-by-side layout on wide terminal, first line:\n%s", firstLine)
	}
}

func TestBannerNarrowSkipsQRGracefully(t *testing.T) {
	var buf bytes.Buffer
	d := sampleBannerData()
	d.WidthOverride = 44
	d.ForceNoColor = true
	PrintBanner(&buf, d)
	out := buf.String()
	if strings.Contains(out, "Scan WebUI QR") {
		t.Fatalf("expected QR box skipped on ultra-narrow (<48 cols) terminal")
	}
	if !strings.Contains(out, "cleanRelay_Go v4.0.0") {
		t.Fatalf("expected main banner box to remain visible")
	}
}

func TestMaskToken(t *testing.T) {
	if got := MaskToken("cr_1234567890abcd"); got != "cr_••••abcd" {
		t.Fatalf("MaskToken = %q, want cr_••••abcd", got)
	}
	if got := MaskToken("short"); got != "••••" {
		t.Fatalf("MaskToken(short) = %q, want ••••", got)
	}
}
