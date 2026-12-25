package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContainerSecuritySettings(t *testing.T) {
	for name, test := range map[string]struct {
		yaml             string
		seccomp, selinux bool
		bad              string
	}{
		"not set":        {seccomp: true},
		"both changed":   {yaml: "    seccompDefault: \"off\"\n    selinux: \"on\"\n", selinux: true},
		"without quotes": {yaml: "    seccompDefault: false\n    selinux: true\n", selinux: true},
		"empty":          {yaml: "    selinux:\n", seccomp: true, bad: "selinux must be"},
		"typing error":   {yaml: "    selinux: \"yess\"\n", seccomp: true, bad: "selinux must be"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("currentProfile: default\nprofiles:\n  default:\n    logLevel: INFO\n"+test.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			yamlConfig, err := loadYAMLFile(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg := &Config{}
			cfg.SetYamlConfig(yamlConfig)
			loadConfigValues(cfg)
			if cfg.SeccompDefault != test.seccomp || cfg.SELinux != test.selinux {
				t.Errorf("seccompDefault %t, selinux %t", cfg.SeccompDefault, cfg.SELinux)
			}
			err = ValidateConfig(cfg)
			if test.bad == "" && err != nil && strings.Contains(err.Error(), "must be on or off") {
				t.Errorf("refused: %v", err)
			}
			if test.bad != "" && (err == nil || !strings.Contains(err.Error(), test.bad)) {
				t.Errorf("not refused: %v", err)
			}
		})
	}
}
