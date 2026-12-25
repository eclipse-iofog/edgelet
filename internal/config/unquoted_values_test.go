package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValuesWithoutQuotes(t *testing.T) {
	const head = "currentProfile: default\nprofiles:\n  default:\n    iofogUuid: node-1\n"
	for name, test := range map[string]struct {
		yaml                 string
		watchdog, dev, tls   bool
		disk                 float64
		guard                int64
		change, prune, grace int
	}{
		"not set": {disk: 10, change: 20, grace: 90},
		"true and numbers": {
			yaml:     "    watchdogEnabled: true\n    devMode: true\n    secureMode: true\n    diskLimit: 50.5\n    edgeGuardFrequency: 3600\n    changeFrequency: 5\n    pruningFrequency: 24\n    shutdownGracePeriodSeconds: 30\n",
			watchdog: true, dev: true, tls: true, disk: 50.5, guard: 3600, change: 5, prune: 24, grace: 30,
		},
		"false":        {yaml: "    watchdogEnabled: false\n    devMode: false\n    secureMode: false\n", disk: 10, change: 20, grace: 90},
		"quoted false": {yaml: "    watchdogEnabled: \"false\"\n    devMode: \"false\"\n    secureMode: \"false\"\n", disk: 10, change: 20, grace: 90},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(head+test.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			// The second round reads what a save has written.
			for _, round := range []string{"file", "saved file"} {
				yamlConfig, err := loadYAMLFile(path)
				if err != nil {
					t.Fatal(err)
				}
				cfg := &Config{}
				cfg.SetYamlConfig(yamlConfig)
				loadConfigValues(cfg)
				if cfg.WatchdogEnabled != test.watchdog || cfg.DevMode != test.dev || cfg.SecureMode != test.tls {
					t.Errorf("%s: watchdogEnabled %t, devMode %t, secureMode %t", round, cfg.WatchdogEnabled, cfg.DevMode, cfg.SecureMode)
				}
				if cfg.DiskLimit != test.disk || cfg.EdgeGuardFrequency != test.guard || cfg.ChangeFrequency != test.change ||
					cfg.PruningFrequency != int64(test.prune) || cfg.ShutdownGracePeriodSeconds != test.grace {
					t.Errorf("%s: diskLimit %v, edgeGuardFrequency %d, changeFrequency %d, pruningFrequency %d, shutdownGracePeriodSeconds %d",
						round, cfg.DiskLimit, cfg.EdgeGuardFrequency, cfg.ChangeFrequency, cfg.PruningFrequency, cfg.ShutdownGracePeriodSeconds)
				}
				if err := SaveConfigWithYaml(path, yamlConfig); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDevModeFalseTurnsItOff(t *testing.T) {
	for value, want := range map[string]bool{"on": true, "true": true, "off": false, "false": false, "False": false} {
		cfg := &Config{DevMode: !want}
		if devModeEqual(value, cfg.DevMode) {
			t.Errorf("%s counts as no change", value)
		}
		if err := cfg.setConfigField("devMode", value, ""); err != nil {
			t.Fatal(err)
		}
		if cfg.DevMode != want {
			t.Errorf("%s: devMode %t", value, cfg.DevMode)
		}
	}
}
