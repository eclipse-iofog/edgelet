package models

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// YamlConfig represents the root YAML configuration structure
type YamlConfig struct {
	CurrentProfile string                    `json:"currentProfile" yaml:"currentProfile"`
	Profiles       map[string]*ProfileConfig `json:"profiles" yaml:"profiles"`
}

// NewYamlConfig creates a new YamlConfig
func NewYamlConfig() *YamlConfig {
	return &YamlConfig{
		Profiles: make(map[string]*ProfileConfig),
	}
}

// ProfileConfig represents a single profile's configuration
// Uses a map to store all properties for flexible YAML mapping
type ProfileConfig struct {
	Properties map[string]string `json:"-" yaml:",inline"`
}

// NewProfileConfig creates a new ProfileConfig
func NewProfileConfig() *ProfileConfig {
	return &ProfileConfig{
		Properties: make(map[string]string),
	}
}

// GetProperty gets a property value
func (p *ProfileConfig) GetProperty(key string) string {
	if p.Properties == nil {
		return ""
	}
	return p.Properties[key]
}

// SetProperty sets a property value
func (p *ProfileConfig) SetProperty(key, value string) {
	if p.Properties == nil {
		p.Properties = make(map[string]string)
	}
	if value == "" {
		p.Properties[key] = ""
	} else {
		p.Properties[key] = value
	}
}

// UnmarshalYAML reads every property as text. Numbers keep the text of the
// file, and true and false become on and off, the values that a save writes.
// A value that is not a scalar has no text and stays empty.
func (p *ProfileConfig) UnmarshalYAML(value *yaml.Node) error {
	if p.Properties == nil {
		p.Properties = make(map[string]string)
	}

	var m map[string]yaml.Node
	if err := value.Decode(&m); err != nil {
		return err
	}
	for key := range m {
		node := m[key]
		text, err := scalarText(&node)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		p.Properties[key] = text
	}

	return nil
}

func scalarText(node *yaml.Node) (string, error) {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Kind != yaml.ScalarNode {
		return "", nil
	}
	switch node.ShortTag() {
	case "!!null":
		return "", nil
	case "!!bool":
		var on bool
		if err := node.Decode(&on); err != nil {
			return "", err
		}
		if on {
			return "on", nil
		}
		return "off", nil
	default:
		return node.Value, nil
	}
}

// MarshalYAML custom marshaling to output as map
func (p *ProfileConfig) MarshalYAML() (any, error) {
	if p.Properties == nil {
		return make(map[string]string), nil
	}
	return p.Properties, nil
}

// GetProfile gets a profile by name
func (y *YamlConfig) GetProfile(name string) *ProfileConfig {
	if y.Profiles == nil {
		return nil
	}
	return y.Profiles[name]
}
