package gps

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const (
	positionFileName = "gps-position.json"

	// positionSaveInterval limits the writes of a moving node, for the life of an SD card.
	positionSaveInterval = 5 * time.Minute
)

// positionFile keeps the last position that Edgelet found itself, so that it is known
// after a restart before the first lookup or fix.
type positionFile struct {
	mu      sync.Mutex
	path    string // empty without a data directory
	saved   string // coordinates in the file
	savedAt time.Time
}

type savedPosition struct {
	Coordinates string `json:"coordinates"`
}

// restorePosition passes the saved position to the configuration.
func (m *Manager) restorePosition() {
	f := &m.positionFile
	f.mu.Lock()
	defer f.mu.Unlock()
	f.path = ""
	if m.config.DiskDirectory == "" {
		return
	}
	f.path = filepath.Join(m.config.DiskDirectory, positionFileName)
	data, err := os.ReadFile(f.path) // #nosec G304 -- file of the agent in its own data directory
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var position savedPosition
	if err == nil {
		err = json.Unmarshal(data, &position)
	}
	if err == nil {
		err = m.config.RestoreGPSPosition(position.Coordinates)
	}
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Cannot use the saved GPS position: %v", err))
		return
	}
	f.saved = position.Coordinates
}

// savePosition writes a new position to the file. Without now, it waits until the last
// write is old enough; a later scan then saves the position.
func (m *Manager) savePosition(now bool) {
	position := m.config.FoundGPSPosition()
	f := &m.positionFile
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path == "" || position == "" || position == f.saved {
		return
	}
	if !now && !f.savedAt.IsZero() && time.Since(f.savedAt) < positionSaveInterval {
		return
	}
	f.savedAt = time.Now()
	data, err := json.Marshal(savedPosition{Coordinates: position})
	if err == nil {
		err = fsutil.WriteFileAtomic(f.path, data, 0o600)
	}
	if err != nil {
		logging.LogWarn(moduleName, fmt.Sprintf("Cannot save the GPS position: %v", err))
		return
	}
	f.saved = position
}
