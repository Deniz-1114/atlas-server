package server

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestSelfSignedTLSGenerateReloadAndImport(t *testing.T) {
	tmp := t.TempDir()

	if info := GetTLSCertInfo(tmp); info.Exists {
		t.Fatalf("expected no cert initially")
	}

	cert1, info1, err := EnsureTLSCertificate(tmp)
	if err != nil {
		t.Fatalf("EnsureTLSCertificate failed: %v", err)
	}
	if !info1.Exists || info1.Custom || info1.Expired || len(info1.FingerprintSHA256) < 64 {
		t.Fatalf("unexpected cert info: %+v", info1)
	}
	hasLoopback := false
	for _, s := range info1.SANs {
		if s == "127.0.0.1" {
			hasLoopback = true
		}
	}
	if !hasLoopback {
		t.Fatalf("expected 127.0.0.1 in SANs, got %v", info1.SANs)
	}
	if cert1.Leaf == nil {
		t.Fatalf("expected parsed Leaf cert")
	}

	// Subsequent EnsureTLSCertificate reuses existing valid cert (same fingerprint)
	_, info2, err := EnsureTLSCertificate(tmp)
	if err != nil {
		t.Fatalf("second EnsureTLSCertificate failed: %v", err)
	}
	if info2.FingerprintSHA256 != info1.FingerprintSHA256 {
		t.Fatalf("expected persisted cert reuse, got %s vs %s", info2.FingerprintSHA256, info1.FingerprintSHA256)
	}

	// Regenerate produces a new cert and includes extra SAN IP
	_, info3, err := RegenerateSelfSignedCert(tmp, []string{"100.64.12.34"})
	if err != nil {
		t.Fatalf("RegenerateSelfSignedCert failed: %v", err)
	}
	if info3.FingerprintSHA256 == info1.FingerprintSHA256 {
		t.Fatalf("expected new fingerprint after regeneration")
	}
	foundTailscale := false
	for _, s := range info3.SANs {
		if s == "100.64.12.34" {
			foundTailscale = true
		}
	}
	if !foundTailscale {
		t.Fatalf("expected extra SAN 100.64.12.34, got %v", info3.SANs)
	}

	// Invalid custom PEM rejected
	if _, err := ImportCustomTLSCert(tmp, "not-a-cert", "not-a-key"); err == nil {
		t.Fatalf("expected invalid PEM rejection")
	}

	// Valid custom PEM import marks Custom=true
	certPEM, err := ReadTLSCertPEM(tmp)
	if err != nil || !strings.Contains(certPEM, "BEGIN CERTIFICATE") {
		t.Fatalf("ReadTLSCertPEM failed: %v", err)
	}
	_, _, keyPath, _ := tlsPaths(tmp)
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key: %v", err)
	}
	imported, err := ImportCustomTLSCert(tmp, certPEM, string(keyBytes))
	if err != nil {
		t.Fatalf("ImportCustomTLSCert failed: %v", err)
	}
	if !imported.Custom || imported.FingerprintSHA256 != info3.FingerprintSHA256 {
		t.Fatalf("expected custom imported cert with matching fingerprint, got %+v", imported)
	}

	// Verify TLS handshake over loopback pinned strictly to our generated cert
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(certPEM)) {
		t.Fatalf("failed to parse exported cert PEM")
	}
	pair, _, err := EnsureTLSCertificate(tmp)
	if err != nil {
		t.Fatalf("reload pair: %v", err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pair},
	})
	if err != nil {
		t.Fatalf("tls.Listen failed: %v", err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok-tls")
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := client.Get("https://" + ln.Addr().String() + "/health")
	if err != nil {
		t.Fatalf("pinned HTTPS GET failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok-tls" {
		t.Fatalf("unexpected HTTPS body: %q", string(body))
	}
}
