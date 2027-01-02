package config

import (
	"os"
	"path/filepath"
	"testing"
)

func loadGPSTestConfig(t *testing.T, cfg *Config, path, mode string) {
	t.Helper()
	content := "currentProfile: default\nprofiles:\n  default:\n    gpsMode: " + mode + "\n    gpsCoordinates: 1.00000,2.00000\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	reloadGPSTestConfig(t, cfg, path)
}

func reloadGPSTestConfig(t *testing.T, cfg *Config, path string) {
	t.Helper()
	yamlConfig, err := loadYAMLFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetYamlConfig(yamlConfig)
	cfg.SetConfigPath(path)
	loadConfigValues(cfg)
}

func requireGPSCoordinates(t *testing.T, cfg *Config, want string) {
	t.Helper()
	if got := cfg.GetGPSCoordinates(); got != want {
		t.Errorf("coordinates = %q, want %q", got, want)
	}
}

func TestReloadKeepsFoundGPSPosition(t *testing.T) {
	cfg, path := &Config{}, filepath.Join(t.TempDir(), "config.yaml")
	loadGPSTestConfig(t, cfg, path, "dynamic")
	requireGPSCoordinates(t, cfg, "1.00000,2.00000")
	cfg.StoreGPSPosition("dynamic", "41.01510,28.97950")
	for _, mode := range []string{"dynamic", "auto"} {
		loadGPSTestConfig(t, cfg, path, mode)
		requireGPSCoordinates(t, cfg, "41.01510,28.97950")
	}
	for _, mode := range []string{"manual", "off"} {
		loadGPSTestConfig(t, cfg, path, mode)
		requireGPSCoordinates(t, cfg, "1.00000,2.00000")
	}
}

func TestRestoredGPSPositionCountsInAutoAndDynamic(t *testing.T) {
	for mode, want := range map[string]string{
		"auto": "41.01510,28.97950", "dynamic": "41.01510,28.97950", "manual": "1,2", "off": "1,2",
	} {
		cfg := &Config{GPSMode: mode, GPSCoordinates: "1,2"}
		if err := cfg.RestoreGPSPosition("41.0151,28.9795"); err != nil {
			t.Fatal(err)
		}
		requireGPSCoordinates(t, cfg, want)
		if err := cfg.RestoreGPSPosition("91,0"); err == nil {
			t.Error("a position outside the range returned no error")
		}
		requireGPSCoordinates(t, cfg, want)
	}
}

func TestManualModeKeepsFoundGPSPositionInTheFile(t *testing.T) {
	for _, mode := range []string{"manual", "off"} {
		cfg, path := &Config{}, filepath.Join(t.TempDir(), "config.yaml")
		loadGPSTestConfig(t, cfg, path, "auto")
		cfg.StoreGPSPosition("auto", "41.01510,28.97950")
		if errs := cfg.SetConfig(map[string]any{"gps": mode}); len(errs) != 0 {
			t.Fatal(errs)
		}
		reloadGPSTestConfig(t, cfg, path)
		requireGPSCoordinates(t, cfg, "41.01510,28.97950")

		// Coordinates in the same change win.
		if errs := cfg.SetConfig(map[string]any{"gps": mode, "gpsc": "3,4"}); len(errs) != 0 {
			t.Fatal(errs)
		}
		reloadGPSTestConfig(t, cfg, path)
		requireGPSCoordinates(t, cfg, "3.00000,4.00000")
	}
}
