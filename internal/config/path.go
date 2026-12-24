package config

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// ReadYAMLPath returns a YAML value, its source line, and whether it exists.
func ReadYAMLPath(src []byte, path string) (any, int, bool, error) {
	parts, err := parseConfigPath(path)
	if err != nil {
		return nil, 0, false, err
	}
	if len(src) == 0 {
		return nil, 0, false, nil
	}
	if err := validateYAMLDocument(src); err != nil {
		return nil, 0, false, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, 0, false, fmt.Errorf("parse config YAML: %w", err)
	}
	node, exists := yamlPathNode(resolveMapping(&doc), parts)
	if !exists {
		return nil, 0, false, nil
	}
	var value any
	if err := node.Decode(&value); err != nil {
		return nil, 0, false, fmt.Errorf("decode config path %q: %w", path, err)
	}
	return value, node.Line, true, nil
}

// ConfigValues reads multiple paths from one serialized configuration.
func ConfigValues(cfg Config, paths []string) map[string]any {
	values := make(map[string]any, len(paths))
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return values
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return values
	}
	root := resolveMapping(&doc)
	for _, path := range paths {
		parts, err := parseConfigPath(path)
		if err != nil {
			continue
		}
		node, exists := yamlPathNode(root, parts)
		if !exists {
			continue
		}
		var value any
		if err := node.Decode(&value); err == nil {
			values[path] = value
		}
	}
	return values
}

func yamlPathNode(root *yaml.Node, parts []pathPart) (*yaml.Node, bool) {
	node := root
	for _, part := range parts {
		if node == nil {
			return nil, false
		}
		if part.array {
			if node.Kind != yaml.SequenceNode || part.index >= len(node.Content) {
				return nil, false
			}
			node = node.Content[part.index]
			continue
		}
		_, child := patchMappingEntry(node, part.key)
		if child == nil {
			return nil, false
		}
		node = child
	}
	return node, node != nil
}
