package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"anthology-dav/config"
)

const (
	tlsDirName       = "tls"
	tlsCertFile      = "server.crt"
	tlsKeyFile       = "server.key"
	tlsCustomMarker  = "custom.flag"
	selfSignedDays   = 825
	maxCertFileBytes = 512 * 1024
)

// TLSCertInfo describes the currently persisted HTTPS/TLS certificate.
type TLSCertInfo struct {
	Exists            bool     `json:"exists"`
	Custom            bool     `json:"custom"`
	Subject           string   `json:"subject,omitempty"`
	FingerprintSHA256 string   `json:"fingerprint_sha256,omitempty"`
	NotBefore         int64    `json:"not_before,omitempty"`
	NotAfter          int64    `json:"not_after,omitempty"`
	Expired           bool     `json:"expired"`
	SANs              []string `json:"sans,omitempty"`
	CertPath          string   `json:"cert_path,omitempty"`
}

func tlsPaths(dataDir string) (dir, certPath, keyPath, markerPath string) {
	dir = filepath.Join(strings.TrimSpace(dataDir), tlsDirName)
	return dir,
		filepath.Join(dir, tlsCertFile),
		filepath.Join(dir, tlsKeyFile),
		filepath.Join(dir, tlsCustomMarker)
}

// EnsureTLSCertificate loads an existing valid certificate pair from <dataDir>/tls/,
// or generates a fresh self-signed ECDSA P-256 certificate covering loopback, localhost,
// atlas.local, and all currently detected LAN / Tailscale IPv4 addresses.
func EnsureTLSCertificate(dataDir string) (tls.Certificate, TLSCertInfo, error) {
	if strings.TrimSpace(dataDir) == "" {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("TLS requires a persistent dataDir")
	}
	_, certPath, keyPath, markerPath := tlsPaths(dataDir)
	if cert, info, err := loadTLSPair(certPath, keyPath, markerPath); err == nil && !info.Expired {
		return cert, info, nil
	}
	return RegenerateSelfSignedCert(dataDir, nil)
}

// RegenerateSelfSignedCert creates and persists a new ECDSA P-256 self-signed certificate.
// Optional extraIPs are merged with loopback and all detected LAN IPv4 addresses.
func RegenerateSelfSignedCert(dataDir string, extraIPs []string) (tls.Certificate, TLSCertInfo, error) {
	if strings.TrimSpace(dataDir) == "" {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("TLS requires a persistent dataDir")
	}
	dir, certPath, keyPath, markerPath := tlsPaths(dataDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("create tls dir: %w", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("generate ECDSA key: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("generate cert serial: %w", err)
	}

	ipSeen := map[string]bool{}
	var ipSANs []net.IP
	addIP := func(raw string) {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil {
			return
		}
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
		key := ip.String()
		if !ipSeen[key] {
			ipSeen[key] = true
			ipSANs = append(ipSANs, ip)
		}
	}
	addIP("127.0.0.1")
	addIP("::1")
	lan := config.DetectLANAddresses(config.DefaultPort)
	addIP(lan.PrimaryIP)
	for _, s := range lan.AllIPs {
		addIP(s)
	}
	for _, s := range extraIPs {
		addIP(s)
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "Atlas Server Local",
			Organization: []string{"Atlas Server"},
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(selfSignedDays * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost", "atlas.local", "atlas-server.local"},
		IPAddresses:           ipSANs,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("create self-signed cert: %w", err)
	}

	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("marshal EC key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(certPath, certPEM, 0644); err != nil {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("write cert: %w", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("write key: %w", err)
	}
	_ = os.Remove(markerPath)

	return loadTLSPair(certPath, keyPath, markerPath)
}

// ImportCustomTLSCert validates a user-supplied PEM certificate/key pair and persists it.
func ImportCustomTLSCert(dataDir, certPEM, keyPEM string) (TLSCertInfo, error) {
	if strings.TrimSpace(dataDir) == "" {
		return TLSCertInfo{}, fmt.Errorf("TLS requires a persistent dataDir")
	}
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return TLSCertInfo{}, fmt.Errorf("both certificate and private key PEM are required")
	}
	if len(certPEM) > maxCertFileBytes || len(keyPEM) > maxCertFileBytes {
		return TLSCertInfo{}, fmt.Errorf("certificate or key PEM exceeds 512 KB limit")
	}
	if _, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM)); err != nil {
		return TLSCertInfo{}, fmt.Errorf("invalid certificate/key PEM pair: %w", err)
	}

	dir, certPath, keyPath, markerPath := tlsPaths(dataDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return TLSCertInfo{}, err
	}
	if err := os.WriteFile(certPath, []byte(strings.TrimSpace(certPEM)+"\n"), 0644); err != nil {
		return TLSCertInfo{}, err
	}
	if err := os.WriteFile(keyPath, []byte(strings.TrimSpace(keyPEM)+"\n"), 0600); err != nil {
		return TLSCertInfo{}, err
	}
	_ = os.WriteFile(markerPath, []byte("custom\n"), 0644)

	_, info, err := loadTLSPair(certPath, keyPath, markerPath)
	return info, err
}

// GetTLSCertInfo inspects the current persisted TLS certificate (if any).
func GetTLSCertInfo(dataDir string) TLSCertInfo {
	if strings.TrimSpace(dataDir) == "" {
		return TLSCertInfo{}
	}
	_, certPath, keyPath, markerPath := tlsPaths(dataDir)
	_, info, err := loadTLSPair(certPath, keyPath, markerPath)
	if err != nil {
		return TLSCertInfo{Exists: false}
	}
	return info
}

// ReadTLSCertPEM returns the public certificate PEM (never the private key) for client export/pinning.
func ReadTLSCertPEM(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("dataDir is required")
	}
	_, certPath, _, _ := tlsPaths(dataDir)
	raw, err := os.ReadFile(certPath)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func loadTLSPair(certPath, keyPath, markerPath string) (tls.Certificate, TLSCertInfo, error) {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, TLSCertInfo{}, err
	}
	if len(pair.Certificate) == 0 {
		return tls.Certificate{}, TLSCertInfo{}, fmt.Errorf("empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return tls.Certificate{}, TLSCertInfo{}, err
	}
	pair.Leaf = leaf

	sum := sha256.Sum256(leaf.Raw)
	hexStr := strings.ToUpper(hex.EncodeToString(sum[:]))
	var fp strings.Builder
	for i := 0; i < len(hexStr); i += 2 {
		if i > 0 {
			fp.WriteByte(':')
		}
		fp.WriteString(hexStr[i : i+2])
	}

	var sans []string
	sans = append(sans, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		sans = append(sans, ip.String())
	}
	_, customErr := os.Stat(markerPath)

	info := TLSCertInfo{
		Exists:            true,
		Custom:            customErr == nil,
		Subject:           leaf.Subject.CommonName,
		FingerprintSHA256: fp.String(),
		NotBefore:         leaf.NotBefore.UTC().Unix(),
		NotAfter:          leaf.NotAfter.UTC().Unix(),
		Expired:           time.Now().UTC().After(leaf.NotAfter),
		SANs:              sans,
		CertPath:          certPath,
	}
	return pair, info, nil
}
