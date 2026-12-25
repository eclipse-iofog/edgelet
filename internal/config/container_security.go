package config

import (
	"fmt"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

// readSwitch reads an on or off setting of the profile. Without the key it is
// fallback. A value without quotes, such as true, arrives here as empty. That
// is an error, because the operator set something.
func readSwitch(profile *models.ProfileConfig, key string, fallback bool) (bool, error) {
	value, set := profile.Properties[key]
	if !set {
		return fallback, nil
	}
	on, err := parseSwitch(key, value)
	if err != nil {
		return fallback, err
	}
	return on, nil
}

func parseSwitch(key, value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on", "true":
		return true, nil
	case "off", "false":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be \"on\" or \"off\", with the quotes", key)
	}
}
