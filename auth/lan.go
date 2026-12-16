package auth

import (
	"crypto/subtle"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultAuthMaxFailures   = 10
	defaultAuthWindow        = 5 * time.Minute
	defaultAuthLockout       = 5 * time.Minute
	defaultMaxTrackedAuthIPs = 2048
)

type authAttemptRecord struct {
	failures    []time.Time
	lockedUntil time.Time
	lastSeen    time.Time
}

// AuthRateLimiter tracks failed HTTP Basic Auth attempts per client IP and enforces a temporary lockout.
type AuthRateLimiter struct {
	mu          sync.Mutex
	maxFailures int
	window      time.Duration
	lockout     time.Duration
	nowFn       func() time.Time
	records     map[string]*authAttemptRecord
}

// NewAuthRateLimiter creates a per-IP Basic Auth sliding-window rate limiter.
func NewAuthRateLimiter(maxFailures int, window, lockout time.Duration) *AuthRateLimiter {
	if maxFailures <= 0 {
		maxFailures = defaultAuthMaxFailures
	}
	if window <= 0 {
		window = defaultAuthWindow
	}
	if lockout <= 0 {
		lockout = defaultAuthLockout
	}
	return &AuthRateLimiter{
		maxFailures: maxFailures,
		window:      window,
		lockout:     lockout,
		nowFn:       time.Now,
		records:     make(map[string]*authAttemptRecord),
	}
}

func (l *AuthRateLimiter) Allow(ip string) (bool, int) {
	if l == nil || ip == "" {
		return true, 0
	}
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()

	rec, ok := l.records[ip]
	if !ok {
		return true, 0
	}
	if now.Before(rec.lockedUntil) {
		secs := int(rec.lockedUntil.Sub(now).Seconds()) + 1
		if secs < 1 {
			secs = 1
		}
		return false, secs
	}
	return true, 0
}

func (l *AuthRateLimiter) RecordFailure(ip string) (bool, int) {
	if l == nil || ip == "" {
		return false, 0
	}
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.records) >= defaultMaxTrackedAuthIPs {
		l.evictStaleLocked(now)
	}
	rec, ok := l.records[ip]
	if !ok {
		rec = &authAttemptRecord{}
		l.records[ip] = rec
	}
	rec.lastSeen = now
	cutoff := now.Add(-l.window)
	kept := rec.failures[:0]
	for _, ts := range rec.failures {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	rec.failures = kept

	if len(rec.failures) >= l.maxFailures {
		rec.lockedUntil = now.Add(l.lockout)
		rec.failures = nil
		secs := int(l.lockout.Seconds())
		if secs < 1 {
			secs = 1
		}
		return true, secs
	}
	return false, 0
}

func (l *AuthRateLimiter) Reset(ip string) {
	if l == nil || ip == "" {
		return
	}
	l.mu.Lock()
	delete(l.records, ip)
	l.mu.Unlock()
}

func (l *AuthRateLimiter) evictStaleLocked(now time.Time) {
	cutoff := now.Add(-l.window)
	for ip, rec := range l.records {
		if now.After(rec.lockedUntil) && rec.lastSeen.Before(cutoff) {
			delete(l.records, ip)
		}
	}
	// If still over capacity, drop oldest arbitrary entries to keep memory bounded.
	if len(l.records) >= defaultMaxTrackedAuthIPs {
		target := defaultMaxTrackedAuthIPs / 2
		for ip := range l.records {
			delete(l.records, ip)
			if len(l.records) <= target {
				break
			}
		}
	}
}

// ParseIPAllowlist parses comma, semicolon, or whitespace separated IP addresses and CIDR blocks.
// An empty input yields (nil, nil), meaning all LAN clients are permitted.
func ParseIPAllowlist(raw string) ([]*net.IPNet, error) {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	})
	if len(tokens) == 0 {
		return nil, nil
	}
	out := make([]*net.IPNet, 0, len(tokens))
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.Contains(tok, "/") {
			_, ipNet, err := net.ParseCIDR(tok)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR in IP allowlist: %q", tok)
			}
			out = append(out, ipNet)
			continue
		}
		ip := net.ParseIP(strings.Trim(tok, "[]"))
		if ip == nil {
			return nil, fmt.Errorf("invalid IP address in allowlist: %q", tok)
		}
		if v4 := ip.To4(); v4 != nil {
			out = append(out, &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)})
		} else {
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)})
		}
	}
	return out, nil
}

// IPAllowlistMiddleware restricts non-loopback requests to the configured IP/CIDR allowlist.
// Loopback addresses (127.0.0.1, ::1) are always allowed so the local app can probe /health.
func IPAllowlistMiddleware(allowed []*net.IPNet, next http.Handler) http.Handler {
	if len(allowed) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := parseRemoteIP(r.RemoteAddr)
		if ip != nil && ip.IsLoopback() {
			next.ServeHTTP(w, r)
			return
		}
		if ip != nil {
			for _, network := range allowed {
				if network.Contains(ip) {
					next.ServeHTTP(w, r)
					return
				}
			}
		}
		log.Printf("[AUTH] Blocked LAN request from %s (outside IP allowlist)", remoteIPString(r.RemoteAddr))
		http.Error(w, "Access denied: client IP is not in the Atlas LAN allowlist", http.StatusForbidden)
	})
}

// LANBasicAuthMiddleware protects non-loopback clients with HTTP Basic Auth.
// Requests from loopback are allowed so the Android app can use its own embedded
// engine without prompting for credentials. This middleware is intended for the
// opt-in LAN sharing mode; HTTP Basic Auth does not encrypt traffic.
func LANBasicAuthMiddleware(username, password string, next http.Handler) http.Handler {
	return LANBasicAuthMiddlewareWithLimiter(username, password, nil, next)
}

// LANBasicAuthMiddlewareWithRateLimit protects non-loopback clients with HTTP Basic Auth
// and optionally rate-limits repeated failed credential attempts per client IP.
func LANBasicAuthMiddlewareWithRateLimit(username, password string, rateLimit bool, next http.Handler) http.Handler {
	var limiter *AuthRateLimiter
	if rateLimit {
		limiter = NewAuthRateLimiter(defaultAuthMaxFailures, defaultAuthWindow, defaultAuthLockout)
	}
	return LANBasicAuthMiddlewareWithLimiter(username, password, limiter, next)
}

// LANBasicAuthMiddlewareWithLimiter protects non-loopback clients with HTTP Basic Auth
// using the supplied optional AuthRateLimiter.
func LANBasicAuthMiddlewareWithLimiter(username, password string, limiter *AuthRateLimiter, next http.Handler) http.Handler {
	if username == "" || password == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CORS preflight contains no private payload and must be allowed through;
		// the actual request is still challenged unless it carries valid credentials.
		if r.Method == http.MethodOptions || isLoopbackRemote(r.RemoteAddr) {
			next.ServeHTTP(w, r)
			return
		}
		clientIP := remoteIPString(r.RemoteAddr)
		if limiter != nil {
			if ok, retrySec := limiter.Allow(clientIP); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(retrySec))
				http.Error(w, "Too many failed authentication attempts. Please try again later.", http.StatusTooManyRequests)
				return
			}
		}
		u, p, ok := r.BasicAuth()
		if ok && subtle.ConstantTimeCompare([]byte(u), []byte(username)) == 1 &&
			subtle.ConstantTimeCompare([]byte(p), []byte(password)) == 1 {
			if limiter != nil {
				limiter.Reset(clientIP)
			}
			next.ServeHTTP(w, r)
			return
		}
		// Only penalize requests that actually presented invalid credentials, so initial
		// unauthenticated 401 discovery challenges from VLC/Kodi/browsers never trigger lockout.
		if ok && limiter != nil {
			if locked, retrySec := limiter.RecordFailure(clientIP); locked {
				log.Printf("[AUTH] Rate-limited %s for %ds after repeated failed logins", clientIP, retrySec)
				w.Header().Set("Retry-After", strconv.Itoa(retrySec))
				http.Error(w, "Too many failed authentication attempts. Please try again later.", http.StatusTooManyRequests)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="Atlas LAN", charset="UTF-8"`)
		http.Error(w, "Atlas LAN access requires valid credentials", http.StatusUnauthorized)
	})
}

func parseRemoteIP(remoteAddr string) net.IP {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = strings.Trim(remoteAddr, "[]")
	}
	// Strip IPv6 zone identifier if present (e.g., fe80::1%wlan0)
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return nil
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

func remoteIPString(remoteAddr string) string {
	if ip := parseRemoteIP(remoteAddr); ip != nil {
		return ip.String()
	}
	return strings.TrimSpace(remoteAddr)
}

func isLoopbackRemote(remoteAddr string) bool {
	ip := parseRemoteIP(remoteAddr)
	return ip != nil && ip.IsLoopback()
}

// IsAdminProtectedRequest returns true for mutating or sensitive endpoints that require
// the optional Admin API token while leaving playback/read-only endpoints accessible.
func IsAdminProtectedRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	method := strings.ToUpper(r.Method)
	if method == http.MethodOptions {
		return false
	}
	path := r.URL.Path

	// Sensitive backup export contains playlists, channel overrides, and library metadata.
	if path == "/api/backup" {
		return true
	}

	// Mutating API routes (reload, playlists, upload, delete, health check, prefs, EPG refresh,
	// backup restore, library edits, UI prefs, media upload/delete, radio station edits).
	if strings.HasPrefix(path, "/api/") {
		switch path {
		case "/api/auth/login", "/api/auth/logout", "/api/auth/register":
			return false
		}
		return method != http.MethodGet && method != http.MethodHead
	}

	// Mutating WebDAV operations (e.g. MKCOL search watchlist, PUT, DELETE, MOVE, COPY).
	if strings.HasPrefix(path, "/dav") {
		switch method {
		case http.MethodGet, http.MethodHead, "PROPFIND":
			return false
		default:
			return true
		}
	}

	return false
}

// ExtractAdminToken reads an admin token from X-Atlas-Token, Authorization: Bearer <token>,
// or the query parameter ?token=<token> (used for browser backup downloads).
// Returns (token, provided).
func ExtractAdminToken(r *http.Request) (string, bool) {
	if hdr := strings.TrimSpace(r.Header.Get("X-Atlas-Token")); hdr != "" {
		return hdr, true
	}
	if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); len(authHdr) > 7 &&
		strings.EqualFold(authHdr[:7], "Bearer ") {
		tok := strings.TrimSpace(authHdr[7:])
		if tok != "" {
			return tok, true
		}
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		return q, true
	}
	return "", false
}

// AdminTokenMiddleware enforces an optional admin API token on mutating and sensitive routes
// for non-loopback clients, enabling read-only playback sharing on the LAN even when Basic Auth
// is disabled or shared with viewers.
//
// Clients can send the token via X-Atlas-Token (compatible alongside HTTP Basic Auth),
// Authorization: Bearer <token>, or ?token=<token>. Loopback requests bypass the check.
func AdminTokenMiddleware(adminToken string, limiter *AuthRateLimiter, next http.Handler) http.Handler {
	adminToken = strings.TrimSpace(adminToken)
	if adminToken == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !IsAdminProtectedRequest(r) || isLoopbackRemote(r.RemoteAddr) {
			next.ServeHTTP(w, r)
			return
		}
		clientIP := remoteIPString(r.RemoteAddr)
		if limiter != nil {
			if ok, retrySec := limiter.Allow(clientIP); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(retrySec))
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"too many failed authentication attempts","code":"rate_limited"}`))
				return
			}
		}

		providedTok, hasTok := ExtractAdminToken(r)
		if hasTok && subtle.ConstantTimeCompare([]byte(providedTok), []byte(adminToken)) == 1 {
			if limiter != nil {
				limiter.Reset(clientIP)
			}
			next.ServeHTTP(w, r)
			return
		}

		if hasTok && limiter != nil {
			if locked, retrySec := limiter.RecordFailure(clientIP); locked {
				log.Printf("[AUTH] Rate-limited %s for %ds after repeated invalid admin tokens", clientIP, retrySec)
				w.Header().Set("Retry-After", strconv.Itoa(retrySec))
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"too many failed authentication attempts","code":"rate_limited"}`))
				return
			}
		}

		log.Printf("[AUTH] Rejected read-only LAN call %s %s from %s (missing/invalid admin token)", r.Method, r.URL.Path, clientIP)
		w.Header().Set("X-Atlas-Admin-Required", "1")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"admin API token required (send X-Atlas-Token or Authorization: Bearer)","code":"admin_token_required"}`))
	})
}
