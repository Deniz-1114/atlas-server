package providers

// YouTube audio-only resolution for the music player.
//
// Why the VISIONOS client: as of the measurements in YoutubeExplode's
// VideoController (2026-10) and yt-dlp 2026-10, the Android, iOS and
// TVHTML5_SIMPLY_EMBEDDED_PLAYER profiles are refused without a PO token
// (403, or "no longer supported in this application"), while VISIONOS is
// handed plain, directly playable URLs with no token and no JavaScript.
//
// Why no n-parameter solver: the n transform only throttles a URL. For a
// ~130 kbps audio track even a heavily throttled URL keeps up, so the
// player-side JS engine that video needs is not required here. If probing
// shows real underruns, this is the place to hang a solver.
//
// Why session reset: a VISIONOS session can start answering 403 for every
// URL, and discarding the visitor data is what clears it. That is honest
// state handling, not evasion: no cookies are forged and no identity is
// spoofed beyond the client profile YouTube itself serves.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	ytVisionOSName    = "VISIONOS"
	ytVisionOSVersion = "1.02.2"
	ytVisionOSUA      = "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15"
	ytPlayerEndpoint  = "https://www.youtube.com/youtubei/v1/player"
	ytVisitorEndpoint = "https://www.youtube.com/youtubei/v1/visitor_id"
)

// ytAudioFormat is one audio-only format from a player answer.
type ytAudioFormat struct {
	Itag      int    `json:"itag"`
	URL       string `json:"url"`
	MimeType  string `json:"mimeType"`
	Bitrate   int    `json:"bitrate"`
	Codec     string `json:"-"`
	Container string `json:"-"`
	// Ciphered formats cannot be used without a signature solver.
	Ciphered bool `json:"-"`
}

// YTAudioStream is the resolved audio for one video.
type YTAudioStream struct {
	VideoID       string            `json:"video_id"`
	Title         string            `json:"title"`
	Author        string            `json:"author"`
	URL           string            `json:"url"`
	Itag          int               `json:"itag"`
	MimeType      string            `json:"mime_type"`
	Codec         string            `json:"codec"`
	Bitrate       int               `json:"bitrate"`
	LengthSeconds int               `json:"length_seconds"`
	Headers       map[string]string `json:"headers,omitempty"`
}

// ytPlayerAnswer is the subset of an Innertube player answer we act on.
type ytPlayerAnswer struct {
	Playability struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"playabilityStatus"`
	Streaming struct {
		Adaptive []struct {
			Itag      int    `json:"itag"`
			URL       string `json:"url"`
			MimeType  string `json:"mimeType"`
			Bitrate   int    `json:"bitrate"`
			Cipher    string `json:"signatureCipher"`
			CipherAlt string `json:"cipher"`
		} `json:"adaptiveFormats"`
		Formats []struct {
			Itag     int    `json:"itag"`
			URL      string `json:"url"`
			MimeType string `json:"mimeType"`
			Bitrate  int    `json:"bitrate"`
		} `json:"formats"`
	} `json:"streamingData"`
	Details struct {
		VideoID  string `json:"videoId"`
		Title    string `json:"title"`
		Author   string `json:"author"`
		Length   string `json:"lengthSeconds"`
		IsLive   bool   `json:"isLiveContent"`
		ShortDes string `json:"shortDescription"`
	} `json:"videoDetails"`
}

// ytMusicSession keeps the visitor identity a VISIONOS client is expected to
// carry, and can be reset when YouTube starts refusing the whole session.
type ytMusicSession struct {
	mu          sync.Mutex
	visitorData string
	resets      int
	lastReset   time.Time
}

var ytSession = &ytMusicSession{}

// visitor returns the current visitor data, fetching one on first use.
// An empty string is acceptable: the client still works without it, it is
// only needed to look like a session that has already browsed.
func (s *ytMusicSession) visitor(ctx context.Context) string {
	s.mu.Lock()
	vd := s.visitorData
	s.mu.Unlock()
	if vd != "" {
		return vd
	}
	fetched := fetchYTVisitorData(ctx)
	if fetched == "" {
		return ""
	}
	s.mu.Lock()
	if s.visitorData == "" {
		s.visitorData = fetched
	}
	vd = s.visitorData
	s.mu.Unlock()
	return vd
}

// reset discards the visitor data so the next call starts a new session.
// Rate-limited: a 403 storm must not turn into a request storm.
func (s *ytMusicSession) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.lastReset) < 30*time.Second {
		return
	}
	s.visitorData = ""
	s.resets++
	s.lastReset = time.Now()
}

// YTMusicSessionStats reports how the session is doing, for /api/status.
func YTMusicSessionStats() map[string]any {
	ytSession.mu.Lock()
	defer ytSession.mu.Unlock()
	return map[string]any{
		"visitor_cached": ytSession.visitorData != "",
		"resets":         ytSession.resets,
	}
}

// ytResetMusicSessionForTest clears the global session between tests.
func ytResetMusicSessionForTest() {
	ytSession.mu.Lock()
	defer ytSession.mu.Unlock()
	ytSession.visitorData = ""
	ytSession.resets = 0
}

// fetchYTVisitorData asks YouTube for a visitor id in the VISIONOS client
// context. Any failure is non-fatal.
func fetchYTVisitorData(ctx context.Context) string {
	payload := map[string]any{"context": ytVisionOSContext("")}
	b, code, err := PostJSON(ctx, ytVisitorEndpoint, payload, map[string]string{"User-Agent": ytVisionOSUA})
	if err != nil || code != http.StatusOK {
		return ""
	}
	var out struct {
		Response struct {
			VisitorData string `json:"visitorData"`
		} `json:"responseContext"`
		VisitorData string `json:"visitorData"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return ""
	}
	if out.Response.VisitorData != "" {
		return out.Response.VisitorData
	}
	return out.VisitorData
}

func ytVisionOSContext(visitorData string) map[string]any {
	client := map[string]any{
		"clientName":    ytVisionOSName,
		"clientVersion": ytVisionOSVersion,
		"hl":            "tr",
		"gl":            "TR",
		"userAgent":     ytVisionOSUA,
	}
	if visitorData != "" {
		client["visitorData"] = visitorData
	}
	return map[string]any{"client": client}
}

// ytPlayerPayload builds the player request body for one video.
func ytPlayerPayload(videoID, visitorData string) map[string]any {
	return map[string]any{
		"context":        ytVisionOSContext(visitorData),
		"videoId":        videoID,
		"contentCheckOk": true,
		"racyCheckOk":    true,
	}
}

// parseYTPlayerAnswer decodes a player answer, returning nil on bad JSON.
func parseYTPlayerAnswer(b []byte) *ytPlayerAnswer {
	var a ytPlayerAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		return nil
	}
	return &a
}

// isBotRefusal reports whether the answer is YouTube refusing the client
// rather than the video being unavailable. Those two need different actions:
// a refusal may clear on a new session, an unavailable video never will.
func (a *ytPlayerAnswer) isBotRefusal() bool {
	if a == nil {
		return false
	}
	if !strings.EqualFold(a.Playability.Status, "LOGIN_REQUIRED") {
		return false
	}
	reason := strings.ToLower(a.Playability.Reason)
	return strings.Contains(reason, "bot") || strings.Contains(reason, "protect our community")
}

// isPlayable reports whether the answer carries any usable address.
func (a *ytPlayerAnswer) isPlayable() bool {
	if a == nil {
		return false
	}
	for _, f := range a.Streaming.Adaptive {
		if f.URL != "" {
			return true
		}
	}
	for _, f := range a.Streaming.Formats {
		if f.URL != "" {
			return true
		}
	}
	return false
}

// audioFormats flattens the answer into audio-only candidates, best first.
func (a *ytPlayerAnswer) audioFormats() []ytAudioFormat {
	if a == nil {
		return nil
	}
	out := make([]ytAudioFormat, 0, 8)
	for _, f := range a.Streaming.Adaptive {
		if !strings.HasPrefix(strings.ToLower(f.MimeType), "audio/") {
			continue
		}
		ciphered := f.URL == "" && (f.Cipher != "" || f.CipherAlt != "")
		if f.URL == "" && !ciphered {
			continue
		}
		out = append(out, ytAudioFormat{
			Itag:     f.Itag,
			URL:      f.URL,
			MimeType: f.MimeType,
			Bitrate:  f.Bitrate,
			Codec:    ytCodecFromMime(f.MimeType),
			Ciphered: ciphered,
		})
	}
	// Muxed formats are a last resort: they carry video we do not want, but
	// they are better than silence when no audio-only track is offered.
	for _, f := range a.Streaming.Formats {
		if f.URL == "" || !strings.HasPrefix(strings.ToLower(f.MimeType), "video/") {
			continue
		}
		out = append(out, ytAudioFormat{
			Itag:      f.Itag,
			URL:       f.URL,
			MimeType:  f.MimeType,
			Bitrate:   f.Bitrate,
			Codec:     ytCodecFromMime(f.MimeType),
			Container: "mp4",
		})
	}
	sortYTFormats(out)
	return out
}

// ytCodecFromMime pulls the codec out of "audio/webm; codecs=\"opus\"".
func ytCodecFromMime(mime string) string {
	low := strings.ToLower(mime)
	if i := strings.Index(low, "codecs="); i >= 0 {
		c := low[i+len("codecs="):]
		c = strings.Trim(c, "\" ")
		if j := strings.IndexAny(c, ";\""); j >= 0 {
			c = c[:j]
		}
		return strings.TrimSpace(c)
	}
	switch {
	case strings.Contains(low, "audio/webm"):
		return "opus"
	case strings.Contains(low, "audio/mp4"):
		return "aac"
	case strings.Contains(low, "audio/mpeg"):
		return "mp3"
	}
	return ""
}

// sortYTFormats puts the best candidate first: unciphered before ciphered,
// audio-only before muxed, then by bitrate. The order is what the caller
// plays, so it must be deterministic.
func sortYTFormats(f []ytAudioFormat) {
	rank := func(x ytAudioFormat) int {
		switch {
		case x.Ciphered:
			return 2
		case strings.HasPrefix(strings.ToLower(x.MimeType), "video/"):
			return 1
		}
		return 0
	}
	// Insertion sort: the lists are tiny (a handful of formats).
	for i := 1; i < len(f); i++ {
		for j := i; j > 0; j-- {
			better := rank(f[j]) < rank(f[j-1]) ||
				(rank(f[j]) == rank(f[j-1]) && f[j].Bitrate > f[j-1].Bitrate)
			if !better {
				break
			}
			f[j], f[j-1] = f[j-1], f[j]
		}
	}
}

// fetchYTPlayerAnswer asks the VISIONOS client for one video.
func fetchYTPlayerAnswer(ctx context.Context, videoID, visitorData string) *ytPlayerAnswer {
	b, code, err := PostJSON(ctx, ytPlayerEndpoint, ytPlayerPayload(videoID, visitorData),
		map[string]string{"User-Agent": ytVisionOSUA})
	if err != nil || code != http.StatusOK {
		return nil
	}
	return parseYTPlayerAnswer(b)
}

// ResolveYTAudio returns the best audio stream for a video id.
//
// The retry rule: one refusal means the session may be dead, so it is reset
// and the video is asked exactly once more. Anything else (a private video,
// a removed one) is returned as an error straight away, because repeating it
// would only cost the caller a round trip.
func ResolveYTAudio(ctx context.Context, videoIDOrURL string) (*YTAudioStream, error) {
	videoID := ExtractYouTubeID(videoIDOrURL)
	if videoID == "" {
		return nil, fmt.Errorf("not a YouTube video: %q", videoIDOrURL)
	}

	for attempt := 0; attempt < 2; attempt++ {
		answer := fetchYTPlayerAnswer(ctx, videoID, ytSession.visitor(ctx))
		if answer == nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if answer.isBotRefusal() {
			ytSession.reset()
			continue
		}
		formats := answer.audioFormats()
		if len(formats) == 0 {
			reason := strings.TrimSpace(answer.Playability.Reason)
			if reason == "" {
				reason = "no audio format offered"
			}
			return nil, fmt.Errorf("unplayable: %s", reason)
		}
		best := formats[0]
		if best.Ciphered {
			return nil, fmt.Errorf("only ciphered formats offered for %s (needs a signature solver)", videoID)
		}
		return &YTAudioStream{
			VideoID:       videoID,
			Title:         answer.Details.Title,
			Author:        answer.Details.Author,
			URL:           best.URL,
			Itag:          best.Itag,
			MimeType:      best.MimeType,
			Codec:         best.Codec,
			Bitrate:       best.Bitrate,
			LengthSeconds: parseDurationSeconds(answer.Details.Length),
			Headers:       map[string]string{"User-Agent": ytVisionOSUA},
		}, nil
	}
	return nil, fmt.Errorf("YouTube refused the session for %s after a reset", videoID)
}

// ProbeYTAudioURL checks that a resolved URL actually serves bytes, and
// reports the status code. The music player calls this before handing a URL
// to the client so a dead stream shows as an error, not as silence.
func ProbeYTAudioURL(ctx context.Context, rawURL string, headers map[string]string) (int, error) {
	hdrs := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		hdrs[k] = v
	}
	// Two bytes is enough: YouTube answers 206 for a satisfiable range and
	// 403 for a session it has stopped trusting.
	hdrs["Range"] = "bytes=0-1"
	_, code, _, _, err := FetchBytes(ctx, http.MethodGet, rawURL, hdrs, nil)
	if err != nil {
		return 0, err
	}
	return code, nil
}
