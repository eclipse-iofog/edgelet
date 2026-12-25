package config

import "strings"

// ParseSecureMode interprets secureMode config values. Only explicit off/false
// synonyms disable TLS verification; everything else enables secure mode.
func ParseSecureMode(value string) bool { return !isOff(value) }

// isOff reports whether an on or off setting has one of the values for off.
func isOff(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "false", "0", "no":
		return true
	default:
		return false
	}
}

// normalizeSecureModeYAML persists canonical on/off strings in config YAML.
func normalizeSecureModeYAML(value string) string {
	if ParseSecureMode(value) {
		return "on"
	}
	return "off"
}
