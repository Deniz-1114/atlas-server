package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLANBasicAuthMiddleware(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := LANBasicAuthMiddleware("atlas", "secret", next)

	tests := []struct {
		name       string
		remoteAddr string
		username   string
		password   string
		method     string
		want       int
	}{
		{name: "LAN request requires auth", remoteAddr: "192.168.1.20:4000", want: http.StatusUnauthorized},
		{name: "CORS preflight allowed", remoteAddr: "192.168.1.20:4000", want: http.StatusNoContent, method: http.MethodOptions},
		{name: "valid credentials", remoteAddr: "192.168.1.20:4000", username: "atlas", password: "secret", want: http.StatusNoContent},
		{name: "invalid credentials", remoteAddr: "192.168.1.20:4000", username: "atlas", password: "wrong", want: http.StatusUnauthorized},
		{name: "IPv4 loopback bypass", remoteAddr: "127.0.0.1:4000", want: http.StatusNoContent},
		{name: "IPv6 loopback bypass", remoteAddr: "[::1]:4000", want: http.StatusNoContent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := tt.method
			if method == "" {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, "/health", nil)
			req.RemoteAddr = tt.remoteAddr
			if tt.username != "" {
				req.SetBasicAuth(tt.username, tt.password)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestParseIPAllowlistAndMiddleware(t *testing.T) {
	if nets, err := ParseIPAllowlist("  , \n "); err != nil || len(nets) != 0 {
		t.Fatalf("expected empty allowlist, got %v (err=%v)", nets, err)
	}
	if _, err := ParseIPAllowlist("192.168.1.0/24, not-an-ip"); err == nil {
		t.Fatalf("expected error for invalid IP entry")
	}
	if _, err := ParseIPAllowlist("192.168.1.0/99"); err == nil {
		t.Fatalf("expected error for invalid CIDR prefix")
	}

	nets, err := ParseIPAllowlist("192.168.1.0/24, 100.64.0.5\nfd00::/8")
	if err != nil || len(nets) != 3 {
		t.Fatalf("expected 3 parsed entries, got %d (err=%v)", len(nets), err)
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := IPAllowlistMiddleware(nets, next)

	cases := []struct {
		remote string
		want   int
	}{
		{"127.0.0.1:1234", http.StatusOK},
		{"[::1]:1234", http.StatusOK},
		{"[::ffff:127.0.0.1]:1234", http.StatusOK},
		{"192.168.1.42:5555", http.StatusOK},
		{"100.64.0.5:8080", http.StatusOK},
		{"[fd12::1]:9000", http.StatusOK},
		{"192.168.2.10:5555", http.StatusForbidden},
		{"100.64.0.6:8080", http.StatusForbidden},
		{"10.0.0.5:8080", http.StatusForbidden},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/live.m3u", nil)
		req.RemoteAddr = tc.remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("remote %s: got %d, want %d", tc.remote, w.Code, tc.want)
		}
	}
}

func TestLANBasicAuthRateLimiting(t *testing.T) {
	now := time.Unix(1765000000, 0)
	limiter := NewAuthRateLimiter(3, 5*time.Minute, 2*time.Minute)
	limiter.nowFn = func() time.Time { return now }

	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := LANBasicAuthMiddlewareWithLimiter("atlas", "secret", limiter, next)

	// Unauthenticated 401 probes must NOT consume failure quota
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "/live.m3u", nil)
		req.RemoteAddr = "192.168.1.50:1000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("probe %d: expected 401, got %d", i, w.Code)
		}
	}

	// 2 bad password attempts -> 401; 3rd -> 429 Too Many Requests with Retry-After
	for i := 1; i <= 3; i++ {
		req := httptest.NewRequest(http.MethodGet, "/live.m3u", nil)
		req.RemoteAddr = "192.168.1.50:1001"
		req.SetBasicAuth("atlas", "badpass")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		want := http.StatusUnauthorized
		if i == 3 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("bad attempt %d: expected %d, got %d", i, want, w.Code)
		}
		if i == 3 && w.Header().Get("Retry-After") == "" {
			t.Fatalf("expected Retry-After header on 429 response")
		}
	}

	// While locked out, even correct credentials from the same IP get 429
	reqLocked := httptest.NewRequest(http.MethodGet, "/live.m3u", nil)
	reqLocked.RemoteAddr = "192.168.1.50:1002"
	reqLocked.SetBasicAuth("atlas", "secret")
	wLocked := httptest.NewRecorder()
	h.ServeHTTP(wLocked, reqLocked)
	if wLocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected locked IP to stay 429, got %d", wLocked.Code)
	}

	// A different LAN IP is unaffected
	reqOther := httptest.NewRequest(http.MethodGet, "/live.m3u", nil)
	reqOther.RemoteAddr = "192.168.1.99:2000"
	reqOther.SetBasicAuth("atlas", "secret")
	wOther := httptest.NewRecorder()
	h.ServeHTTP(wOther, reqOther)
	if wOther.Code != http.StatusNoContent {
		t.Fatalf("expected other IP 204, got %d", wOther.Code)
	}

	// After lockout expires, valid credentials succeed and reset state
	now = now.Add(3 * time.Minute)
	reqAfter := httptest.NewRequest(http.MethodGet, "/live.m3u", nil)
	reqAfter.RemoteAddr = "192.168.1.50:1003"
	reqAfter.SetBasicAuth("atlas", "secret")
	wAfter := httptest.NewRecorder()
	h.ServeHTTP(wAfter, reqAfter)
	if wAfter.Code != http.StatusNoContent {
		t.Fatalf("expected 204 after lockout expiry, got %d", wAfter.Code)
	}
}

func TestAdminTokenMiddlewareReadOnlyVsAdmin(t *testing.T) {
	now := time.Unix(1765000000, 0)
	limiter := NewAuthRateLimiter(2, 5*time.Minute, 2*time.Minute)
	limiter.nowFn = func() time.Time { return now }

	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := AdminTokenMiddleware("super-secret-token-123", limiter, next)

	tests := []struct {
		name   string
		method string
		target string
		remote string
		header map[string]string
		want   int
	}{
		{"read live.m3u allowed", http.MethodGet, "/live.m3u", "192.168.1.20:1000", nil, http.StatusOK},
		{"read radio.m3u allowed", http.MethodGet, "/radio.m3u", "192.168.1.20:1000", nil, http.StatusOK},
		{"read media.m3u allowed", http.MethodGet, "/media.m3u", "192.168.1.20:1000", nil, http.StatusOK},
		{"read api status allowed", http.MethodGet, "/api/status", "192.168.1.20:1000", nil, http.StatusOK},
		{"read webdav PROPFIND allowed", "PROPFIND", "/dav/", "192.168.1.20:1000", nil, http.StatusOK},
		{"CORS OPTIONS allowed", http.MethodOptions, "/api/live/reload", "192.168.1.20:1000", nil, http.StatusOK},
		{"loopback POST reload allowed", http.MethodPost, "/api/live/reload", "127.0.0.1:1000", nil, http.StatusOK},
		{"LAN POST reload blocked without token", http.MethodPost, "/api/live/reload", "192.168.1.20:1000", nil, http.StatusForbidden},
		{"LAN GET backup blocked without token", http.MethodGet, "/api/backup", "192.168.1.20:1000", nil, http.StatusForbidden},
		{"LAN PUT extra-sources blocked without token", http.MethodPut, "/api/live/extra-sources", "192.168.1.20:1000", nil, http.StatusForbidden},
		{"LAN DELETE radio blocked without token", http.MethodDelete, "/api/radio/custom-1", "192.168.1.20:1000", nil, http.StatusForbidden},
		{"LAN WebDAV MKCOL blocked without token", "MKCOL", "/dav/Watchlist/Matrix", "192.168.1.20:1000", nil, http.StatusForbidden},
		{"LAN POST reload with X-Atlas-Token allowed", http.MethodPost, "/api/live/reload", "192.168.1.20:1000", map[string]string{"X-Atlas-Token": "super-secret-token-123"}, http.StatusOK},
		{"LAN POST reload with Basic + X-Atlas-Token allowed", http.MethodPost, "/api/live/reload", "192.168.1.20:1000", map[string]string{"Authorization": "Basic YXRsYXM6c2VjcmV0", "X-Atlas-Token": "super-secret-token-123"}, http.StatusOK},
		{"LAN POST reload with Bearer allowed", http.MethodPost, "/api/live/reload", "192.168.1.20:1000", map[string]string{"Authorization": "Bearer super-secret-token-123"}, http.StatusOK},
		{"LAN GET backup with query token allowed", http.MethodGet, "/api/backup?download=1&token=super-secret-token-123", "192.168.1.20:1000", nil, http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, nil)
			req.RemoteAddr = tc.remote
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d (body=%s)", w.Code, tc.want, w.Body.String())
			}
		})
	}

	// Bad tokens trigger rate limiter on 2nd failure
	for i := 1; i <= 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/live/reload", nil)
		req.RemoteAddr = "192.168.1.77:5000"
		req.Header.Set("X-Atlas-Token", "wrong-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		want := http.StatusForbidden
		if i == 2 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("bad token %d: got %d, want %d", i, w.Code, want)
		}
	}
}
