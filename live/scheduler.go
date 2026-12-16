package live

import (
	"context"
	"log"
	"sync"
	"time"
)

// SchedulerStatus reports the live state of the background auto-refresh loop.
type SchedulerStatus struct {
	Enabled         bool   `json:"enabled"`
	IntervalHours   int    `json:"interval_hours"`
	AutoHealthCheck bool   `json:"auto_health_check"`
	Running         bool   `json:"running"`
	LastRunAt       int64  `json:"last_run_at,omitempty"`
	NextRunAt       int64  `json:"next_run_at,omitempty"`
	LastError       string `json:"last_error,omitempty"`
}

var (
	schedMu     sync.RWMutex
	schedStatus SchedulerStatus
	schedActive bool
	schedWakeCh = make(chan struct{}, 1)
)

// NormalizeAutoRefreshHours clamps an auto-refresh interval to the supported values: 0 (off), 6, 12, or 24.
func NormalizeAutoRefreshHours(hours int) int {
	switch {
	case hours <= 0:
		return 0
	case hours <= 6:
		return 6
	case hours <= 12:
		return 12
	default:
		return 24
	}
}

func notifySchedulerConfigChanged() {
	cfg := GetExtraSourcesConfig()
	hours := NormalizeAutoRefreshHours(cfg.AutoRefreshHours)
	schedMu.Lock()
	schedStatus.IntervalHours = hours
	schedStatus.Enabled = hours > 0
	schedStatus.AutoHealthCheck = cfg.AutoHealthCheck
	if hours == 0 {
		schedStatus.NextRunAt = 0
	} else if schedActive {
		schedStatus.NextRunAt = time.Now().Add(time.Duration(hours) * time.Hour).Unix()
	}
	schedMu.Unlock()

	select {
	case schedWakeCh <- struct{}{}:
	default:
	}
}

// GetSchedulerStatus returns the current background auto-refresh configuration and schedule timestamps.
func GetSchedulerStatus() SchedulerStatus {
	cfg := GetExtraSourcesConfig()
	hours := NormalizeAutoRefreshHours(cfg.AutoRefreshHours)
	schedMu.RLock()
	st := schedStatus
	schedMu.RUnlock()
	st.IntervalHours = hours
	st.Enabled = hours > 0
	st.AutoHealthCheck = cfg.AutoHealthCheck
	if !st.Enabled {
		st.NextRunAt = 0
	}
	return st
}

// StartAutoRefreshLoop runs the periodic playlist + EPG (+ optional stream health) refresher until ctx is cancelled.
func StartAutoRefreshLoop(ctx context.Context) {
	schedMu.Lock()
	if schedActive {
		schedMu.Unlock()
		notifySchedulerConfigChanged()
		return
	}
	schedActive = true
	schedMu.Unlock()

	go func() {
		defer func() {
			schedMu.Lock()
			schedActive = false
			schedStatus.Running = false
			schedStatus.NextRunAt = 0
			schedMu.Unlock()
		}()

		for {
			cfg := GetExtraSourcesConfig()
			hours := NormalizeAutoRefreshHours(cfg.AutoRefreshHours)

			schedMu.Lock()
			schedStatus.IntervalHours = hours
			schedStatus.Enabled = hours > 0
			schedStatus.AutoHealthCheck = cfg.AutoHealthCheck
			if hours <= 0 {
				schedStatus.NextRunAt = 0
				schedMu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-schedWakeCh:
					continue
				}
			}
			waitDur := time.Duration(hours) * time.Hour
			schedStatus.NextRunAt = time.Now().Add(waitDur).Unix()
			schedMu.Unlock()

			timer := time.NewTimer(waitDur)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-schedWakeCh:
				timer.Stop()
				continue
			case <-timer.C:
			}

			runScheduledRefresh(ctx)
		}
	}()
}

func runScheduledRefresh(parent context.Context) {
	cfg := GetExtraSourcesConfig()
	hours := NormalizeAutoRefreshHours(cfg.AutoRefreshHours)
	if hours <= 0 {
		return
	}
	schedMu.Lock()
	schedStatus.Running = true
	schedStatus.LastError = ""
	schedMu.Unlock()

	log.Printf("[SCHED] Starting scheduled live refresh (every %dh, health=%v)...", hours, cfg.AutoHealthCheck)
	runCtx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()

	_, stats := ReloadChannels(runCtx)
	RefreshEPG(runCtx)
	if cfg.AutoHealthCheck && parent.Err() == nil {
		StartStreamHealthCheck(false)
	}
	epgSt := GetEPGStatus()
	log.Printf("[SCHED] Finished scheduled refresh: %d channels (+%d mirrors, +%d extra), EPG %d channels",
		stats.TotalChannels, stats.ExtraBackups, stats.ExtraChannels, epgSt.ChannelsMatched)

	schedMu.Lock()
	schedStatus.Running = false
	schedStatus.LastRunAt = time.Now().Unix()
	if parent.Err() != nil {
		schedStatus.LastError = parent.Err().Error()
	}
	schedMu.Unlock()
}
