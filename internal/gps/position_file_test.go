package gps

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func startWithDirectory(t *testing.T, m *managerTest, dir string) {
	t.Helper()
	m.cfg.DiskDirectory = dir
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
}

func TestPositionIsKnownAfterRestart(t *testing.T) {
	dir := t.TempDir()
	useIPLookup(t, answerIPPlace)
	before := newManagerTest(t, "auto", "", 0)
	startWithDirectory(t, before, dir)
	before.waitFor(t, "41.01510,28.97950", HealthStatusHealthy)
	if err := before.Stop(); err != nil {
		t.Fatal(err)
	}

	useIPLookup(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) })
	after := newManagerTest(t, "auto", "", 0)
	startWithDirectory(t, after, dir)
	after.waitFor(t, "41.01510,28.97950", HealthStatusIPError)

	manual := newManagerTest(t, "manual", "", 0)
	startWithDirectory(t, manual, dir)
	if got := manual.coordinates(); got != "0,0" {
		t.Errorf("manual coordinates = %s", got)
	}
}

func TestDamagedPositionFileIsIgnored(t *testing.T) {
	for _, content := range []string{"", "{", `{"coordinates":""}`, `{"coordinates":"100,0"}`, `{"coordinates":"NaN,0"}`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, positionFileName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		m := newManagerTest(t, "dynamic", "", 0)
		startWithDirectory(t, m, dir)
		if got := m.coordinates(); got != "0,0" {
			t.Errorf("file %q: coordinates = %s", content, got)
		}
	}
}

func TestPositionFileIsWrittenSeldom(t *testing.T) {
	m := newManagerTest(t, "dynamic", "", 0)
	path := filepath.Join(t.TempDir(), positionFileName)
	startWithDirectory(t, m, filepath.Dir(path))
	requireFile := func(want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != `{"coordinates":"`+want+`"}` {
			t.Errorf("file = %s, %v, want %s", data, err, want)
		}
	}
	save := func(position string, now bool) {
		m.cfg.StoreGPSPosition("dynamic", position)
		m.savePosition(now)
	}
	save("1.00000,1.00000", false)
	requireFile("1.00000,1.00000")
	save("2.00000,2.00000", false)
	requireFile("1.00000,1.00000")
	m.positionFile.savedAt = time.Now().Add(-positionSaveInterval)
	save("2.00000,2.00000", false)
	requireFile("2.00000,2.00000")
	save("3.00000,3.00000", false)
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	requireFile("3.00000,3.00000")
}
