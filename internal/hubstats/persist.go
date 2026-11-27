package hubstats

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

// PersistTo restores the tracker from path, then saves it there every interval while it
// changes. The returned stop function writes a final save and waits for it; call it once
// on shutdown. A missing file starts empty; an unreadable one is logged and replaced.
func (t *Tracker) PersistTo(path string, interval time.Duration) (stop func()) {
	if errLoad := t.Load(path); errLoad != nil {
		log.Warnf("hub stats: starting empty, could not load %s: %v", path, errLoad)
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	// Read the baseline here, not in the goroutine, so updates made before it starts are saved.
	saved := t.changeCount()
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		save := func() {
			current := t.changeCount()
			if current == saved {
				return
			}
			if errSave := t.Save(path); errSave != nil {
				log.Warnf("hub stats: %v", errSave)
				return
			}
			saved = current
		}
		for {
			select {
			case <-ticker.C:
				save()
			case <-done:
				save()
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-finished
		})
	}
}

// fileState is the saved form: the activity tables plus the usage history buckets.
// Files written before history existed load with empty history.
type fileState struct {
	Snapshot
	Hourly []historyEntry `json:"hourly,omitempty"`
	Daily  []historyEntry `json:"daily,omitempty"`
}

// Load replaces the tracker tables with the state saved at path. A missing file is
// not an error.
func (t *Tracker) Load(path string) error {
	data, errRead := os.ReadFile(path)
	if errors.Is(errRead, fs.ErrNotExist) {
		return nil
	}
	if errRead != nil {
		return errRead
	}
	var state fileState
	if errDecode := json.Unmarshal(data, &state); errDecode != nil {
		return errDecode
	}
	snapshot := state.Snapshot
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clients = make(map[string]*Client, len(snapshot.Clients))
	for i := range snapshot.Clients {
		client := snapshot.Clients[i]
		if client.ID != "" {
			t.clients[client.ID] = &client
		}
	}
	t.rejected = make(map[string]*RejectedClient, len(snapshot.Rejected))
	for i := range snapshot.Rejected {
		entry := snapshot.Rejected[i]
		if entry.IP != "" {
			t.rejected[entry.IP] = &entry
		}
	}
	t.accounts = make(map[string]*TokenUsage, len(snapshot.Accounts))
	for id, usage := range snapshot.Accounts {
		usage := usage
		t.accounts[id] = &usage
	}
	t.hourly = historyBuckets(state.Hourly)
	t.daily = historyBuckets(state.Daily)
	t.pruneHistoryLocked(t.now().UTC().Truncate(time.Hour))
	return nil
}

// Save writes the current tables to path atomically, readable only by the owner.
func (t *Tracker) Save(path string) error {
	state := fileState{Snapshot: t.Snapshot()}
	t.mu.Lock()
	state.Hourly = historyEntries(t.hourly)
	state.Daily = historyEntries(t.daily)
	t.mu.Unlock()
	data, errEncode := json.Marshal(state)
	if errEncode != nil {
		return fmt.Errorf("encode stats: %w", errEncode)
	}
	tmp, errCreate := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if errCreate != nil {
		return fmt.Errorf("save stats: %w", errCreate)
	}
	_, errWrite := tmp.Write(data)
	errClose := tmp.Close()
	if errWrite == nil {
		errWrite = errClose
	}
	if errWrite == nil {
		errWrite = os.Rename(tmp.Name(), path)
	}
	if errWrite != nil {
		if errRemove := os.Remove(tmp.Name()); errRemove != nil && !errors.Is(errRemove, fs.ErrNotExist) {
			log.Debugf("hub stats: remove %s: %v", tmp.Name(), errRemove)
		}
		return fmt.Errorf("save stats to %s: %w", path, errWrite)
	}
	return nil
}

func (t *Tracker) changeCount() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.changes
}
