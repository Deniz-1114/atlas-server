package mobile

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestLogRingBufferBasics(t *testing.T) {
	buf := &logRingBuffer{}
	if got := buf.Snapshot(); got != "" {
		t.Fatalf("expected empty snapshot, got %q", got)
	}

	_, _ = buf.Write([]byte("first line\r\nsecond line\npartial"))
	got := buf.Snapshot()
	want := "first line\nsecond line\npartial"
	if got != want {
		t.Fatalf("snapshot mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	buf.Clear()
	if got := buf.Snapshot(); got != "" {
		t.Fatalf("expected empty snapshot after clear, got %q", got)
	}
}

func TestLogRingBufferEvictionAndLineLimit(t *testing.T) {
	buf := &logRingBuffer{}
	for i := 0; i < maxLogLines+25; i++ {
		_, _ = fmt.Fprintf(buf, "line-%d\n", i)
	}

	lines := strings.Split(buf.Snapshot(), "\n")
	if len(lines) != maxLogLines {
		t.Fatalf("expected %d lines, got %d", maxLogLines, len(lines))
	}
	if lines[0] != "line-25" {
		t.Fatalf("expected oldest kept line to be line-25, got %q", lines[0])
	}
	if lines[len(lines)-1] != fmt.Sprintf("line-%d", maxLogLines+24) {
		t.Fatalf("unexpected newest line: %q", lines[len(lines)-1])
	}

	buf.Clear()
	huge := strings.Repeat("x", maxLogLineBytes+500) + "\n"
	_, _ = buf.Write([]byte(huge))
	if gotLen := len(buf.Snapshot()); gotLen != maxLogLineBytes {
		t.Fatalf("expected truncated length %d, got %d", maxLogLineBytes, gotLen)
	}
}

func TestStoppedStateDefaults(t *testing.T) {
	if IsRunning() {
		t.Fatalf("expected server not running initially")
	}
	if got := GetUptimeSeconds(); got != 0 {
		t.Fatalf("expected 0 uptime when stopped, got %d", got)
	}
	if got := GetBaseURL(); got != "" {
		t.Fatalf("expected empty base URL when stopped, got %q", got)
	}
	if got := GetLANURL(); got != "" {
		t.Fatalf("expected empty LAN URL when stopped, got %q", got)
	}
}

func TestTier3LogCapacitySecurityConfigAndUIPrefs(t *testing.T) {
	if maxLogLines < 2000 {
		t.Fatalf("expected maxLogLines >= 2000, got %d", maxLogLines)
	}
	if err := SetLANSecurityConfig("192.168.1.0/24, 100.64.0.0/10", true); err != nil {
		t.Fatalf("expected valid allowlist to succeed: %v", err)
	}
	if err := SetLANSecurityConfig("not-a-valid-ip", true); err == nil {
		t.Fatalf("expected invalid allowlist to return error")
	}
	_ = SetLANSecurityConfig("", true)
	SetUIPrefs("light", "ocean", "en")
	SetUIPrefs("dark", "coral", "tr")
}

func TestTier4TLSAdminTokenMediaAndRadioBindings(t *testing.T) {
	tmp := t.TempDir()

	SetAdminToken("tok-test-123")
	SetTLSConfig(true)
	SetExtraMediaDir("")
	t.Cleanup(func() {
		SetAdminToken("")
		SetTLSConfig(false)
	})

	certJSON, err := RegenerateTLSCert(tmp, "100.64.9.9")
	if err != nil || !strings.Contains(certJSON, `"exists":true`) || !strings.Contains(certJSON, "100.64.9.9") {
		t.Fatalf("RegenerateTLSCert failed: err=%v json=%s", err, certJSON)
	}
	if pem, err := GetTLSCertPEM(tmp); err != nil || !strings.Contains(pem, "BEGIN CERTIFICATE") {
		t.Fatalf("GetTLSCertPEM failed: err=%v", err)
	}
	if info := GetTLSCertInfo(tmp); !strings.Contains(info, `"fingerprint_sha256"`) {
		t.Fatalf("unexpected GetTLSCertInfo: %s", info)
	}

	if got := ListLocalMedia(tmp); got != "[]" {
		t.Fatalf("expected empty local media list, got %s", got)
	}
	stJSON, err := AddRadioStation(tmp, "Test Ambient", "https://example.org/radio.mp3", "Ambient", "TR")
	if err != nil || !strings.Contains(stJSON, `"Test Ambient"`) {
		t.Fatalf("AddRadioStation failed: err=%v json=%s", err, stJSON)
	}
	// The catalog is a directory now, so the toggle target is a saved station
	// (directory stations are addressed as "rb_<stationuuid>" and may be hidden
	// before any catalog has ever been fetched).
	var added struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stJSON), &added); err != nil || added.ID == "" {
		t.Fatalf("AddRadioStation returned no id: err=%v json=%s", err, stJSON)
	}
	if err := SetRadioStationEnabled(tmp, added.ID, false); err != nil {
		t.Fatalf("SetRadioStationEnabled failed: %v", err)
	}
	if err := SetRadioStationEnabled(tmp, "rb_not-yet-cached", false); err != nil {
		t.Fatalf("hiding an uncached directory station should succeed: %v", err)
	}
	stations := ListRadioStations(tmp)
	if !strings.Contains(stations, "Test Ambient") {
		t.Fatalf("expected added radio station in list: %s", stations)
	}
}
