package live

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Connected-client tracking.
//
// The server is a plain HTTP origin: a player is "connected" only in the sense
// that it keeps asking for manifests and segments. So a client is identified by
// its address plus its User-Agent and considered connected while it has made a
// request recently; the log keeps it for a while after it goes quiet so the app
// can still answer "what was playing in what".
const (
	clientActiveWindow = 90 * time.Second
	clientKeepAfter    = 30 * time.Minute
	maxClientEntries   = 120
)

// ClientSession is one player seen by the server.
type ClientSession struct {
	// ID is stable for as long as the same address+agent keeps connecting.
	ID        string `json:"id"`
	IP        string `json:"ip"`
	UserAgent string `json:"user_agent"`
	// Client is the friendly name derived from the User-Agent (VLC, TiviMate…).
	Client        string `json:"client"`
	Platform      string `json:"platform,omitempty"`
	Active        bool   `json:"active"`
	FirstSeen     int64  `json:"first_seen"`
	LastSeen      int64  `json:"last_seen"`
	RequestCount  int64  `json:"request_count"`
	ChannelID     string `json:"channel_id,omitempty"`
	ChannelName   string `json:"channel_name,omitempty"`
	LastPath      string `json:"last_path,omitempty"`
	BytesStreamed int64  `json:"bytes_streamed,omitempty"`
}

// ClientsSnapshot is what the app's "connected players" screen renders.
type ClientsSnapshot struct {
	ActiveCount int             `json:"active_count"`
	TotalCount  int             `json:"total_count"`
	Clients     []ClientSession `json:"clients"`
	// UpdatedAt is when this snapshot was taken (unix seconds).
	UpdatedAt int64 `json:"updated_at"`
}

type clientEntry struct {
	session  ClientSession
	lastSeen time.Time
}

var (
	clientsMu      sync.Mutex
	clientSessions = make(map[string]*clientEntry)
)

// clientIdentityKey keys a player by address + agent: the same phone opening VLC
// and a browser is two clients, which is how a person thinks about it too.
func clientIdentityKey(ip, agent string) string {
	return strings.ToLower(strings.TrimSpace(ip)) + "\x00" + strings.TrimSpace(agent)
}

// DescribeClient turns a User-Agent into something readable. Players announce
// themselves, but the strings are long and full of version noise.
func DescribeClient(agent string) (name string, platform string) {
	low := strings.ToLower(agent)
	switch {
	case low == "":
		return "Bilinmeyen istemci", ""
	case strings.Contains(low, "tivimate"):
		name = "TiviMate"
	case strings.Contains(low, "iptvx"):
		name = "IPTVX"
	case strings.Contains(low, "ottnavigator"), strings.Contains(low, "ott navigator"):
		name = "OTT Navigator"
	case strings.Contains(low, "kodi"):
		name = "Kodi"
	case strings.Contains(low, "vlc"):
		name = "VLC"
	case strings.Contains(low, "iina"):
		name = "IINA"
	case strings.Contains(low, "mpv"):
		name = "mpv"
	case strings.Contains(low, "infuse"):
		name = "Infuse"
	case strings.Contains(low, "exoplayer"), strings.Contains(low, "androidx.media3"):
		name = "ExoPlayer"
	case strings.Contains(low, "lavf"), strings.Contains(low, "ffmpeg"):
		name = "FFmpeg/ffplay"
	case strings.Contains(low, "sonos"):
		name = "Sonos"
	case strings.Contains(low, "roku"):
		name = "Roku"
	case strings.Contains(low, "appletv"), strings.Contains(low, "tvos"):
		name = "Apple TV"
	case strings.Contains(low, "atlas"):
		name = "Atlas"
	case strings.Contains(low, "dalvik"), strings.Contains(low, "okhttp"):
		name = "Android uygulaması"
	case strings.Contains(low, "curl"):
		name = "curl"
	case strings.Contains(low, "python"), strings.Contains(low, "go-http-client"):
		name = "Betik istemci"
	default:
		name = "Bilinmeyen istemci"
	}

	switch {
	case strings.Contains(low, "android"):
		platform = "Android"
	case strings.Contains(low, "iphone"), strings.Contains(low, "ios"):
		platform = "iOS"
	case strings.Contains(low, "ipad"):
		platform = "iPadOS"
	case strings.Contains(low, "windows"):
		platform = "Windows"
	case strings.Contains(low, "macintosh"), strings.Contains(low, "mac os"):
		platform = "macOS"
	case strings.Contains(low, "linux"):
		platform = "Linux"
	}
	return name, platform
}

// NoteClientRequest records one request from a player and returns the session it
// belongs to. A non-empty channelID/name updates what that player is watching.
func NoteClientRequest(ip, agent, path, channelID, channelName string) ClientSession {
	now := time.Now()
	key := clientIdentityKey(ip, agent)
	clientsMu.Lock()
	defer clientsMu.Unlock()

	pruneClientsLocked(now)

	entry, ok := clientSessions[key]
	if !ok {
		if len(clientSessions) >= maxClientEntries {
			evictOldestClientLocked()
		}
		name, platform := DescribeClient(agent)
		entry = &clientEntry{
			session: ClientSession{
				ID:        clientSessionID(key),
				IP:        strings.TrimSpace(ip),
				UserAgent: strings.TrimSpace(agent),
				Client:    name,
				Platform:  platform,
				FirstSeen: now.Unix(),
			},
		}
		clientSessions[key] = entry
	}
	entry.lastSeen = now
	entry.session.LastSeen = now.Unix()
	entry.session.RequestCount++
	entry.session.LastPath = strings.TrimSpace(path)
	if channelID != "" {
		entry.session.ChannelID = channelID
	}
	if channelName != "" {
		entry.session.ChannelName = channelName
	}
	entry.session.Active = true
	return entry.session
}

// NoteClientBytes adds to the byte count of one session, when it is known.
func NoteClientBytes(ip, agent string, n int64) {
	if n <= 0 {
		return
	}
	key := clientIdentityKey(ip, agent)
	clientsMu.Lock()
	if entry, ok := clientSessions[key]; ok {
		entry.session.BytesStreamed += n
	}
	clientsMu.Unlock()
}

// GetClientsSnapshot returns everyone seen recently, active ones first. Clients
// that have been quiet for longer than clientKeepAfter are dropped.
func GetClientsSnapshot() ClientsSnapshot {
	now := time.Now()
	clientsMu.Lock()
	pruneClientsLocked(now)
	type seenClient struct {
		session  ClientSession
		lastSeen time.Time
	}
	seen := make([]seenClient, 0, len(clientSessions))
	for _, entry := range clientSessions {
		s := entry.session
		s.Active = now.Sub(entry.lastSeen) <= clientActiveWindow
		seen = append(seen, seenClient{session: s, lastSeen: entry.lastSeen})
	}
	clientsMu.Unlock()

	// Order by the precise timestamp, not the unix-seconds field: two players that
	// asked in the same second would otherwise come back in map order.
	sort.Slice(seen, func(i, j int) bool {
		if seen[i].session.Active != seen[j].session.Active {
			return seen[i].session.Active
		}
		return seen[i].lastSeen.After(seen[j].lastSeen)
	})
	out := make([]ClientSession, 0, len(seen))
	for _, sc := range seen {
		out = append(out, sc.session)
	}

	snap := ClientsSnapshot{
		TotalCount: len(out),
		Clients:    out,
		UpdatedAt:  now.Unix(),
	}
	for _, c := range out {
		if c.Active {
			snap.ActiveCount++
		}
	}
	return snap
}

// ResetClients clears the log (the app's "clear list" action).
func ResetClients() {
	clientsMu.Lock()
	clientSessions = make(map[string]*clientEntry)
	clientsMu.Unlock()
}

func pruneClientsLocked(now time.Time) {
	for key, entry := range clientSessions {
		if now.Sub(entry.lastSeen) > clientKeepAfter {
			delete(clientSessions, key)
		}
	}
}

func evictOldestClientLocked() {
	var oldestKey string
	var oldest time.Time
	for key, entry := range clientSessions {
		if oldestKey == "" || entry.lastSeen.Before(oldest) {
			oldestKey = key
			oldest = entry.lastSeen
		}
	}
	if oldestKey != "" {
		delete(clientSessions, oldestKey)
	}
}

// clientSessionID is a short stable handle for a client; the app only uses it to
// key the list, never to address a request.
func clientSessionID(key string) string {
	sum := uint32(2166136261)
	for i := 0; i < len(key); i++ {
		sum ^= uint32(key[i])
		sum *= 16777619
	}
	const hex = "0123456789abcdef"
	out := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		out[i] = hex[sum&0xf]
		sum >>= 4
	}
	return string(out)
}
