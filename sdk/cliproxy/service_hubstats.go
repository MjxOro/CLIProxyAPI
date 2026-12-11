package cliproxy

import (
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	log "github.com/sirupsen/logrus"
)

// quotaSaveEvery is how often each account's latest quota windows are saved for the
// dashboard. Providers report them on every response; saving the newest is enough.
const quotaSaveEvery = 30 * time.Second

// startHubStats opens the hub dashboard database (hub.db) in dir, importing the older
// hubstats.json once, and keeps every account's last reported quota windows in it so the
// dashboard still shows them after a restart. The returned function stops both and saves
// what is pending; it is nil when the database could not be opened.
func (s *Service) startHubStats(dir string) func() {
	tracker := hubstats.Default()
	if errOpen := tracker.Open(filepath.Join(dir, "hub.db"), filepath.Join(dir, "hubstats.json")); errOpen != nil {
		log.Warnf("hub stats: dashboard activity will not be recorded: %v", errOpen)
		return nil
	}
	saved := map[string]time.Time{}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(quotaSaveEvery)
		defer ticker.Stop()
		for {
			s.saveQuotaObservations(tracker, saved)
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		s.saveQuotaObservations(tracker, saved)
		tracker.Close()
	}
}

// saveQuotaObservations hands accounts' quota states that changed since the last call to
// the tracker. saved remembers the observation time last handed over per account.
func (s *Service) saveQuotaObservations(tracker *hubstats.Tracker, saved map[string]time.Time) {
	if s.coreManager == nil {
		return
	}
	for _, auth := range s.coreManager.List() {
		if auth == nil || auth.Quota.ObservedAt.IsZero() || !auth.Quota.ObservedAt.After(saved[auth.ID]) {
			continue
		}
		state, errMarshal := json.Marshal(auth.Quota)
		if errMarshal != nil {
			log.Debugf("hub stats: encode quota of %s: %v", auth.ID, errMarshal)
			continue
		}
		tracker.SaveQuota(auth.ID, hubstats.SavedQuota{Provider: auth.Provider, ObservedAt: auth.Quota.ObservedAt, State: state})
		saved[auth.ID] = auth.Quota.ObservedAt
	}
}
