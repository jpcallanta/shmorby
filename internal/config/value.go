package config

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// EncodeValue converts a command-line value into YAML for the registered key.
func EncodeValue(key Key, value string, forceString bool) ([]byte, string, error) {
	raw := strings.TrimSpace(value)
	if key.Kind == KindEnum {
		if len(raw) > 0 && (raw[0] == '"' || raw[0] == '\'') {
			var decoded string
			if err := yaml.Unmarshal([]byte(raw), &decoded); err != nil {
				return nil, "", fmt.Errorf("invalid enum value: %w", err)
			}
			raw = decoded
		}
		valid := false
		for _, option := range key.Enum {
			if raw == option {
				valid = true
				break
			}
		}
		if !valid {
			if key.Path == "provider" {
				return nil, "", fmt.Errorf(
					"invalid provider %q (want %s)", raw,
					strings.Join(key.Enum, "|"),
				)
			}
			return nil, "", fmt.Errorf("%s: invalid value %q (want %s)",
				key.Path, raw, strings.Join(key.Enum, "|"))
		}
		data, err := yaml.Marshal(raw)
		if err != nil {
			return nil, "", fmt.Errorf("encode string: %w", err)
		}
		return bytes.TrimSpace(data), raw, nil
	}
	stringValue := key.Kind == KindString ||
		key.Secret && key.Kind != KindYAML && key.Kind != KindStringList
	if forceString || stringValue {
		if !forceString && !key.Secret && len(raw) > 0 &&
			(raw[0] == '"' || raw[0] == '\'') {
			var decoded string
			if err := yaml.Unmarshal([]byte(raw), &decoded); err == nil {
				raw = decoded
			}
		}
		data, err := yaml.Marshal(raw)
		if err != nil {
			return nil, "", fmt.Errorf("encode string: %w", err)
		}
		return bytes.TrimSpace(data), raw, nil
	}
	if key.Kind == KindBool {
		var parsed bool
		switch strings.ToLower(raw) {
		case "true", "yes", "1":
			parsed = true
		case "false", "no", "0":
		default:
			return nil, "", fmt.Errorf("%s: invalid boolean %q", key.Path, raw)
		}
		data, _ := yaml.Marshal(parsed)
		return bytes.TrimSpace(data), fmt.Sprint(parsed), nil
	}
	candidate, err := SetConfigValue(DefaultConfig(), key.Path, []byte(raw))
	if err != nil && key.Kind != KindYAML && key.Kind != KindStringList {
		return nil, "", fmt.Errorf("invalid value for %s: %w", key.Path, err)
	}
	if err == nil && (key.Kind == KindInt || key.Kind == KindFloat) {
		current, readErr := ConfigValue(candidate, key.Path)
		if readErr != nil {
			return nil, "", readErr
		}
		numeric, ok := number(current)
		if !ok || key.MinSet && numeric < key.Min ||
			key.MaxSet && numeric > key.Max {
			return nil, "", fmt.Errorf("%s is outside its allowed range",
				key.Path)
		}
	}
	if _, err := parseValueNode([]byte(raw)); err != nil {
		return nil, "", fmt.Errorf("parse value for %s: %w", key.Path, err)
	}
	return []byte(raw), raw, nil
}

func number(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}
