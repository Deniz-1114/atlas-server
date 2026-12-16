// Package youtube provides Atlas-local YouTube profiles and their library.
// It deliberately does not store Google credentials or impersonate a signed-in
// YouTube account: subscriptions and viewing data belong to Atlas profiles.
package youtube

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound = errors.New("YouTube profile or item not found")
	ErrInvalid  = errors.New("invalid YouTube profile or item")
)

type Video struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Channel          string    `json:"channel,omitempty"`
	ChannelID        string    `json:"channel_id,omitempty"`
	ChannelThumbnail string    `json:"channel_thumbnail,omitempty"`
	Thumbnail        string    `json:"thumbnail,omitempty"`
	Duration    string    `json:"duration,omitempty"`
	PublishedAt   time.Time `json:"published_at,omitempty"`
	PublishedText string    `json:"published_text,omitempty"`
	WatchedAt     time.Time `json:"watched_at,omitempty"`
}

type Channel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Thumbnail string `json:"thumbnail,omitempty"`
}

type Profile struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	CreatedAt     time.Time `json:"created_at"`
	Subscriptions []Channel `json:"subscriptions"`
	History       []Video   `json:"history"`
	WatchLater    []Video   `json:"watch_later"`
}

type diskState struct {
	Users map[string][]Profile `json:"users"`
}

type Store struct {
	mu    sync.RWMutex
	path  string
	state diskState
}

func NewStore(path string) (*Store, error) {
	s := &Store{path: path, state: diskState{Users: make(map[string][]Profile)}}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, &s.state); err != nil {
			return nil, err
		}
		if s.state.Users == nil {
			s.state.Users = make(map[string][]Profile)
		}
	}
	return s, nil
}

func (s *Store) persistLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func randomID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func ensureDefault(profiles []Profile) []Profile {
	if len(profiles) == 0 {
		return []Profile{{ID: "default", Name: "Personal", CreatedAt: time.Now().UTC(), Subscriptions: []Channel{}, History: []Video{}, WatchLater: []Video{}}}
	}
	return profiles
}

func cloneProfile(p Profile) Profile {
	p.Subscriptions = append([]Channel(nil), p.Subscriptions...)
	p.History = append([]Video(nil), p.History...)
	p.WatchLater = append([]Video(nil), p.WatchLater...)
	return p
}

func (s *Store) Profiles(user string) ([]Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := len(s.state.Users[user])
	s.state.Users[user] = ensureDefault(s.state.Users[user])
	if before == 0 {
		if err := s.persistLocked(); err != nil {
			return nil, err
		}
	}
	out := make([]Profile, 0, len(s.state.Users[user]))
	for _, p := range s.state.Users[user] {
		out = append(out, cloneProfile(p))
	}
	return out, nil
}

func (s *Store) CreateProfile(user, name string) (*Profile, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 48 {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	profiles := ensureDefault(s.state.Users[user])
	if len(profiles) >= 12 {
		return nil, ErrInvalid
	}
	id, err := randomID()
	if err != nil {
		return nil, err
	}
	p := Profile{ID: id, Name: name, CreatedAt: time.Now().UTC(), Subscriptions: []Channel{}, History: []Video{}, WatchLater: []Video{}}
	s.state.Users[user] = append(profiles, p)
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	copy := cloneProfile(p)
	return &copy, nil
}

func (s *Store) DeleteProfile(user, profileID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	profiles := ensureDefault(s.state.Users[user])
	if profileID == "default" {
		return ErrInvalid
	}
	for i, p := range profiles {
		if p.ID == profileID {
			s.state.Users[user] = append(profiles[:i], profiles[i+1:]...)
			return s.persistLocked()
		}
	}
	return ErrNotFound
}

func (s *Store) Profile(user, profileID string) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	profiles := ensureDefault(s.state.Users[user])
	if len(s.state.Users[user]) == 0 {
		s.state.Users[user] = profiles
		if err := s.persistLocked(); err != nil {
			return Profile{}, err
		}
	}
	for _, p := range profiles {
		if p.ID == profileID {
			return cloneProfile(p), nil
		}
	}
	return Profile{}, ErrNotFound
}

func (s *Store) updateProfile(user, profileID string, update func(*Profile) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	profiles := ensureDefault(s.state.Users[user])
	for i := range profiles {
		if profiles[i].ID == profileID {
			if err := update(&profiles[i]); err != nil {
				return err
			}
			s.state.Users[user] = profiles
			return s.persistLocked()
		}
	}
	return ErrNotFound
}

func (s *Store) Follow(user, profileID, channelID, channelName, thumbnail string) error {
	channelID, channelName = strings.TrimSpace(channelID), strings.TrimSpace(channelName)
	thumbnail = strings.TrimSpace(thumbnail)
	if channelID == "" || len(channelID) > 128 || channelName == "" || len(channelName) > 120 || len(thumbnail) > 2048 {
		return ErrInvalid
	}
	return s.updateProfile(user, profileID, func(p *Profile) error {
		for i := range p.Subscriptions {
			if p.Subscriptions[i].ID == channelID {
				p.Subscriptions[i].Name = channelName
				if thumbnail != "" {
					p.Subscriptions[i].Thumbnail = thumbnail
				}
				return nil
			}
		}
		if len(p.Subscriptions) >= 500 {
			return ErrInvalid
		}
		p.Subscriptions = append(p.Subscriptions, Channel{ID: channelID, Name: channelName, Thumbnail: thumbnail})
		sort.Slice(p.Subscriptions, func(i, j int) bool { return strings.ToLower(p.Subscriptions[i].Name) < strings.ToLower(p.Subscriptions[j].Name) })
		return nil
	})
}

func (s *Store) Unfollow(user, profileID, channelID string) error {
	return s.updateProfile(user, profileID, func(p *Profile) error {
		for i, c := range p.Subscriptions {
			if c.ID == channelID {
				p.Subscriptions = append(p.Subscriptions[:i], p.Subscriptions[i+1:]...)
				return nil
			}
		}
		return ErrNotFound
	})
}

func (s *Store) RecordWatch(user, profileID string, video Video) error {
	video.ID = strings.TrimSpace(video.ID)
	video.Title = strings.TrimSpace(video.Title)
	if video.ID == "" || len(video.ID) > 64 || video.Title == "" || len(video.Title) > 400 {
		return ErrInvalid
	}
	video.WatchedAt = time.Now().UTC()
	return s.updateProfile(user, profileID, func(p *Profile) error {
		for i, old := range p.History {
			if old.ID == video.ID {
				p.History = append(p.History[:i], p.History[i+1:]...)
				break
			}
		}
		p.History = append([]Video{video}, p.History...)
		if len(p.History) > 500 {
			p.History = p.History[:500]
		}
		return nil
	})
}

func (s *Store) AddWatchLater(user, profileID string, video Video) error {
	video.ID = strings.TrimSpace(video.ID)
	video.Title = strings.TrimSpace(video.Title)
	if video.ID == "" || len(video.ID) > 64 || video.Title == "" || len(video.Title) > 400 {
		return ErrInvalid
	}
	return s.updateProfile(user, profileID, func(p *Profile) error {
		for _, old := range p.WatchLater {
			if old.ID == video.ID {
				return nil
			}
		}
		if len(p.WatchLater) >= 500 {
			return ErrInvalid
		}
		p.WatchLater = append([]Video{video}, p.WatchLater...)
		return nil
	})
}

func (s *Store) RemoveWatchLater(user, profileID, videoID string) error {
	return s.updateProfile(user, profileID, func(p *Profile) error {
		for i, v := range p.WatchLater {
			if v.ID == videoID {
				p.WatchLater = append(p.WatchLater[:i], p.WatchLater[i+1:]...)
				return nil
			}
		}
		return ErrNotFound
	})
}
