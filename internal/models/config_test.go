package models

import (
	"maps"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestProfileConfigReadsEveryScalarAsText(t *testing.T) {
	for name, test := range map[string]struct {
		yaml string
		want map[string]string
	}{
		"text":        {"a: \"on\"\nb: 'false'\nc: plain", map[string]string{"a": "on", "b": "false", "c": "plain"}},
		"on and off":  {"a: on\nb: off", map[string]string{"a": "on", "b": "off"}},
		"booleans":    {"a: true\nb: false\nc: False", map[string]string{"a": "on", "b": "off", "c": "off"}},
		"numbers":     {"a: 50\nb: 0\nc: 12.50\nd: -1", map[string]string{"a": "50", "b": "0", "c": "12.50", "d": "-1"}},
		"digits only": {"a: 0123456789012345678901234567890", map[string]string{"a": "0123456789012345678901234567890"}},
		"date":        {"a: 2026-01-02", map[string]string{"a": "2026-01-02"}},
		"empty":       {"a:\nb: null\nc: \"\"", map[string]string{"a": "", "b": "", "c": ""}},
		"alias":       {"a: &x true\nb: *x", map[string]string{"a": "on", "b": "on"}},
		"not scalar":  {"a: [1, 2]\nb: {c: 1}", map[string]string{"a": "", "b": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			var profile ProfileConfig
			if err := yaml.Unmarshal([]byte(test.yaml), &profile); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(profile.Properties, test.want) {
				t.Errorf("got %q, want %q", profile.Properties, test.want)
			}
		})
	}
}
