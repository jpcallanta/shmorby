package config

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"shmorby/internal/util"
)

type pathPart struct {
	key   string
	index int
	array bool
}

// SetPath returns a copy of src with the YAML value at path replaced or added.
func SetPath(src []byte, path string, value []byte) ([]byte, error) {
	patched, err := patchSetPath(src, path, value)
	if err != nil {
		return nil, err
	}
	if err := validateYAMLDocument(patched); err != nil {
		return nil, fmt.Errorf("patched YAML is invalid: %w", err)
	}
	return patched, nil
}

func patchSetPath(src []byte, path string, value []byte) ([]byte, error) {
	if len(src) > util.MaxFileReadSize || len(value) > util.MaxFileReadSize {
		return nil, fmt.Errorf("config patch exceeds size limit")
	}
	parts, err := parseConfigPath(path)
	if err != nil {
		return nil, err
	}
	if err := validateYAMLDocument(src); err != nil {
		return nil, err
	}
	var doc yaml.Node
	if len(bytes.TrimSpace(src)) != 0 {
		if err := yaml.Unmarshal(src, &doc); err != nil {
			return nil, fmt.Errorf("parse config YAML: %w", err)
		}
	} else {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode}}
	}
	root := resolveMapping(&doc)
	if root == nil {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode}}
		root = doc.Content[0]
	}
	if pathHasAnchor(root, parts) {
		return nil, fmt.Errorf("cannot patch a YAML anchor or alias")
	}
	valueNode, err := parseValueNode(value)
	if err != nil {
		return nil, fmt.Errorf("parse value: %w", err)
	}
	parent, key, keyNode, current := findPath(root, parts)
	if current != nil {
		if nodeHasAnchor(current) || nodeHasAnchor(keyNode) {
			return nil, fmt.Errorf("cannot patch a YAML anchor or alias")
		}
		return replaceNode(src, keyNode, current, valueNode)
	}
	if parent != nil && parent.Kind == yaml.SequenceNode {
		return insertSequenceItem(src, parent, parts, valueNode)
	}
	if parent == nil || parent.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("parent path for %q is not a mapping", path)
	}
	if nodeHasAnchor(parent) {
		return nil, fmt.Errorf("cannot patch a YAML anchor or alias")
	}
	return insertMappingValue(src, root, parts, key, valueNode)
}

// UnsetPath returns a copy of src with the YAML value at path removed.
func UnsetPath(src []byte, path string) ([]byte, error) {
	patched, err := patchUnsetPath(src, path)
	if err != nil {
		return nil, err
	}
	if err := validateYAMLDocument(patched); err != nil {
		return nil, fmt.Errorf("patched YAML is invalid: %w", err)
	}
	return patched, nil
}

func patchUnsetPath(src []byte, path string) ([]byte, error) {
	if len(src) > util.MaxFileReadSize {
		return nil, fmt.Errorf("config patch exceeds size limit")
	}
	parts, err := parseConfigPath(path)
	if err != nil {
		return nil, err
	}
	if err := validateYAMLDocument(src); err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("parse config YAML: %w", err)
	}
	root := resolveMapping(&doc)
	if root == nil {
		return append([]byte(nil), src...), nil
	}
	if pathHasAnchor(root, parts) {
		return nil, fmt.Errorf("cannot remove a YAML anchor or alias")
	}
	parent, _, keyNode, current := findPath(root, parts)
	if current == nil || parent == nil || keyNode == nil {
		return append([]byte(nil), src...), nil
	}
	if nodeHasAnchor(current) || nodeHasAnchor(keyNode) {
		return nil, fmt.Errorf("cannot remove a YAML anchor or alias")
	}
	return removeNode(src, parent, keyNode, current)
}

func parseConfigPath(path string) ([]pathPart, error) {
	if path == "" {
		return nil, fmt.Errorf("config path is empty")
	}
	var parts []pathPart
	for i := 0; i < len(path); {
		start := i
		for i < len(path) && path[i] != '.' && path[i] != '[' {
			c := path[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
				c >= '0' && c <= '9' || c == '_' || c == '-') {
				return nil, fmt.Errorf("invalid config path %q", path)
			}
			i++
		}
		if i == start {
			return nil, fmt.Errorf("invalid config path %q", path)
		}
		parts = append(parts, pathPart{key: path[start:i]})
		for i < len(path) && path[i] == '[' {
			i++
			if i >= len(path) {
				return nil, fmt.Errorf("invalid config path %q", path)
			}
			if path[i] == '"' {
				start = i
				i++
				for i < len(path) && path[i] != '"' {
					if path[i] == '\\' {
						i++
					}
					i++
				}
				if i >= len(path) {
					return nil, fmt.Errorf("invalid config path %q", path)
				}
				i++
				key, err := strconv.Unquote(path[start:i])
				if err != nil {
					return nil, fmt.Errorf("invalid config path %q: %w", path, err)
				}
				if i >= len(path) || path[i] != ']' {
					return nil, fmt.Errorf("invalid config path %q", path)
				}
				i++
				parts = append(parts, pathPart{key: key})
				continue
			}
			start = i
			for i < len(path) && path[i] >= '0' && path[i] <= '9' {
				i++
			}
			if i == start || i >= len(path) || path[i] != ']' {
				return nil, fmt.Errorf("invalid config path %q", path)
			}
			index, err := strconv.Atoi(path[start:i])
			if err != nil {
				return nil, fmt.Errorf("invalid config path %q: %w", path, err)
			}
			i++
			parts = append(parts, pathPart{index: index, array: true})
		}
		if i < len(path) {
			if path[i] != '.' {
				return nil, fmt.Errorf("invalid config path %q", path)
			}
			i++
		}
	}
	return parts, nil
}

func validateYAMLDocument(src []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(src))
	var doc yaml.Node
	if err := decoder.Decode(&doc); err != nil && err != io.EOF {
		return fmt.Errorf("parse config YAML: %w", err)
	}
	if err := decoder.Decode(&doc); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multi-document YAML is not supported")
		}
		return fmt.Errorf("parse config YAML: %w", err)
	}
	if len(bytes.TrimSpace(src)) == 0 {
		return nil
	}
	var parsed yaml.Node
	if err := yaml.Unmarshal(src, &parsed); err != nil {
		return fmt.Errorf("parse config YAML: %w", err)
	}
	if err := rejectDuplicateKeys(&parsed); err != nil {
		return err
	}
	return nil
}

func rejectDuplicateKeys(node *yaml.Node) error {
	if node.Kind == yaml.MappingNode {
		seen := make(map[string]bool)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind == yaml.ScalarNode {
				if seen[key.Value] {
					return fmt.Errorf("duplicate YAML key %q at line %d",
						key.Value, key.Line)
				}
				seen[key.Value] = true
			}
		}
	}
	for _, child := range node.Content {
		if err := rejectDuplicateKeys(child); err != nil {
			return err
		}
	}
	return nil
}

func parseValueNode(value []byte) (*yaml.Node, error) {
	if err := validateYAMLDocument(value); err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(value, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind == 0 {
		return nil, fmt.Errorf("expected one YAML value")
	}
	return doc.Content[0], nil
}

func findPath(root *yaml.Node, parts []pathPart) (
	parent *yaml.Node, key string, keyNode, value *yaml.Node,
) {
	current := root
	for i, part := range parts {
		if current == nil {
			return nil, "", nil, nil
		}
		parent = current
		if part.array {
			if current.Kind != yaml.SequenceNode ||
				part.index >= len(current.Content) {
				return parent, "", nil, nil
			}
			keyNode = current.Content[part.index]
			value = keyNode
		} else {
			if current.Kind != yaml.MappingNode {
				return nil, "", nil, nil
			}
			key = part.key
			keyNode, value = patchMappingEntry(current, key)
			if keyNode == nil {
				return parent, key, nil, nil
			}
		}
		if i < len(parts)-1 {
			current = value
		}
	}
	return parent, key, keyNode, value
}

func patchMappingEntry(
	mapping *yaml.Node, key string,
) (*yaml.Node, *yaml.Node) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Kind == yaml.ScalarNode &&
			mapping.Content[i].Value == key {
			return mapping.Content[i], mapping.Content[i+1]
		}
	}
	return nil, nil
}

func pathHasAnchor(root *yaml.Node, parts []pathPart) bool {
	node := root
	for _, part := range parts {
		if nodeHasAnchor(node) {
			return true
		}
		if part.array {
			if node.Kind != yaml.SequenceNode || part.index >= len(node.Content) {
				return false
			}
			node = node.Content[part.index]
			continue
		}
		key, value := patchMappingEntry(node, part.key)
		if key == nil {
			return false
		}
		if nodeHasAnchor(key) {
			return true
		}
		node = value
	}
	return nodeHasAnchor(node)
}

func nodeHasAnchor(node *yaml.Node) bool {
	return node != nil && (node.Anchor != "" || node.Kind == yaml.AliasNode)
}

func replaceNode(
	src []byte, keyNode, oldNode, valueNode *yaml.Node,
) ([]byte, error) {
	if keyNode == oldNode {
		return replaceSequenceItem(src, oldNode, valueNode)
	}
	lines := sourceLines(src)
	keyLine := keyNode.Line - 1
	if keyLine < 0 || keyLine >= len(lines) {
		return nil, fmt.Errorf("invalid YAML source position")
	}
	keyIndent := keyNode.Column - 1
	endLine := valueEndLine(lines, keyLine, keyIndent, oldNode)
	if endLine < keyLine {
		endLine = keyLine
	}
	if endLine >= len(lines) {
		return nil, fmt.Errorf("invalid YAML source range")
	}
	line := lines[keyLine]
	inline := oldNode.Line == keyNode.Line &&
		oldNode.Column > keyNode.Column &&
		((oldNode.Style&yaml.FlowStyle != 0) ||
			(oldNode.Kind == yaml.ScalarNode && !isBlockScalar(oldNode)))
	if inline && !isBlockScalar(valueNode) {
		start := oldNode.Column - 1
		prefix := line[:start]
		suffix := inlineComment(line[start:])
		renderNode := valueNode
		if oldNode.Style&yaml.FlowStyle != 0 &&
			(valueNode.Kind == yaml.MappingNode ||
				valueNode.Kind == yaml.SequenceNode) {
			renderNodeCopy := *valueNode
			renderNodeCopy.Style |= yaml.FlowStyle
			renderNode = &renderNodeCopy
		}
		rendered, err := renderValue(renderNode, keyIndent)
		if err != nil {
			return nil, err
		}
		if strings.Contains(rendered, "\n") {
			return nil, fmt.Errorf("cannot replace inline YAML value with a block value")
		}
		lines[keyLine] = prefix + rendered + suffix
		return joinSourceLines(lines, src), nil
	}
	colon := strings.IndexByte(line, ':')
	if colon < 0 {
		return nil, fmt.Errorf("invalid mapping key at line %d", keyNode.Line)
	}
	prefix := line[:colon+1]
	comment := inlineComment(line[colon+1:])
	renderIndent := keyIndent + 2
	if isBlockScalar(valueNode) {
		renderIndent = 0
	}
	rendered, err := renderValue(valueNode, renderIndent)
	if err != nil {
		return nil, err
	}
	insert := []string{prefix}
	if isBlockScalar(valueNode) {
		valueLines := strings.Split(rendered, "\n")
		insert[0] += " " + valueLines[0] + comment
		for _, valueLine := range valueLines[1:] {
			insert = append(insert,
				strings.Repeat(" ", keyIndent)+valueLine)
		}
	} else if !strings.Contains(rendered, "\n") &&
		valueNode.Kind == yaml.ScalarNode {
		insert[0] += " " + rendered + comment
	} else {
		if comment != "" {
			insert[0] += " " + comment
		}
		for _, valueLine := range strings.Split(rendered, "\n") {
			insert = append(insert, strings.Repeat(" ", keyIndent+2)+valueLine)
		}
	}
	lines = append(lines[:keyLine], append(insert, lines[endLine+1:]...)...)
	return joinSourceLines(lines, src), nil
}

func insertMappingValue(src []byte, root *yaml.Node, parts []pathPart,
	key string, value *yaml.Node,
) ([]byte, error) {
	lines := sourceLines(src)
	parent := root
	missing := -1
	indent := 0
	for i, part := range parts[:len(parts)-1] {
		if part.array {
			if parent.Kind != yaml.SequenceNode ||
				part.index >= len(parent.Content) {
				return nil, fmt.Errorf("invalid sequence path")
			}
			parent = parent.Content[part.index]
			continue
		}
		if parent.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("parent path is not a mapping")
		}
		keyNode, child := patchMappingEntry(parent, part.key)
		if child == nil {
			missing = i
			break
		}
		if keyNode != nil {
			indent = keyNode.Column + 1
		}
		parent = child
	}
	if parent.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("parent path is not a mapping")
	}
	insertAt := 0
	if len(parent.Content) > 0 {
		insertAt = maxNodeLine(parent)
	} else if parent.Line > 0 {
		insertAt = parent.Line
		lineIndex := parent.Line - 1
		if lineIndex >= 0 && lineIndex < len(lines) {
			line := lines[lineIndex]
			if colon := strings.IndexByte(line, ':'); colon >= 0 {
				suffix := inlineComment(line[colon+1:])
				valueText := strings.TrimSuffix(line[colon+1:], suffix)
				value := strings.TrimSpace(valueText)
				if value == "{}" || value == "null" || value == "~" {
					lines[lineIndex] = line[:colon+1] + suffix
				}
			}
		}
	}
	if insertAt > len(lines) {
		insertAt = len(lines)
	}
	if insertAt < 0 {
		insertAt = 0
	}
	if len(parent.Content) == 0 && parent.Line == 0 {
		for insertAt < len(lines) {
			line := strings.TrimSpace(lines[insertAt])
			if line != "" && !strings.HasPrefix(line, "#") {
				break
			}
			insertAt++
		}
	}
	newLines := make([]string, 0, len(parts)+2)
	level := indent
	start := len(parts) - 1
	if missing >= 0 {
		start = missing
	}
	for i := start; i < len(parts)-1; i++ {
		if parts[i].array {
			return nil, fmt.Errorf("sequence paths are not supported for writes")
		}
		newLines = append(newLines,
			strings.Repeat(" ", level)+parts[i].key+":")
		level += 2
	}
	key = parts[len(parts)-1].key
	renderIndent := level + 2
	if isBlockScalar(value) {
		renderIndent = 0
	}
	rendered, err := renderValue(value, renderIndent)
	if err != nil {
		return nil, err
	}
	newLines = append(newLines, strings.Repeat(" ", level)+key+":")
	if isBlockScalar(value) {
		valueLines := strings.Split(rendered, "\n")
		newLines[len(newLines)-1] += " " + valueLines[0]
		for _, valueLine := range valueLines[1:] {
			newLines = append(newLines,
				strings.Repeat(" ", level)+valueLine)
		}
	} else if value.Kind == yaml.ScalarNode && !strings.Contains(rendered, "\n") {
		newLines[len(newLines)-1] += " " + rendered
	} else {
		for _, valueLine := range strings.Split(rendered, "\n") {
			newLines = append(newLines,
				strings.Repeat(" ", level+2)+valueLine)
		}
	}
	lines = append(lines[:insertAt], append(newLines, lines[insertAt:]...)...)
	return joinSourceLines(lines, src), nil
}

func replaceSequenceItem(
	src []byte, oldNode, valueNode *yaml.Node,
) ([]byte, error) {
	lines := sourceLines(src)
	lineIndex := oldNode.Line - 1
	if lineIndex < 0 || lineIndex >= len(lines) ||
		oldNode.Kind != yaml.ScalarNode ||
		valueNode.Kind != yaml.ScalarNode {
		return nil, fmt.Errorf("only scalar sequence items can be patched")
	}
	line := lines[lineIndex]
	start := oldNode.Column - 1
	if start < 0 || start > len(line) {
		return nil, fmt.Errorf("invalid YAML source position")
	}
	suffix := inlineComment(line[start:])
	rendered, err := renderValue(valueNode, 0)
	if err != nil {
		return nil, err
	}
	lines[lineIndex] = line[:start] + rendered + suffix
	return joinSourceLines(lines, src), nil
}

func insertSequenceItem(src []byte, sequence *yaml.Node,
	parts []pathPart, value *yaml.Node,
) ([]byte, error) {
	arrayPos := -1
	index := -1
	for i, part := range parts {
		if part.array {
			arrayPos = i
			index = part.index
			break
		}
	}
	if arrayPos < 0 || index != len(sequence.Content) {
		return nil, fmt.Errorf("sequence index must be the next item")
	}
	for _, part := range parts[arrayPos+1:] {
		if part.array {
			return nil, fmt.Errorf("nested sequence insertion is not supported")
		}
	}
	lines := sourceLines(src)
	indent := sequence.Column - 1
	insertAt := maxNodeLine(sequence)
	if len(sequence.Content) == 0 {
		insertAt = sequence.Line
		if sequence.Line > 0 {
			lineIndex := sequence.Line - 1
			line := lines[lineIndex]
			indent = len(line) - len(strings.TrimLeft(line, " ")) + 2
			if colon := strings.IndexByte(line, ':'); colon >= 0 {
				lines[lineIndex] = line[:colon+1] + inlineComment(line[colon+1:])
			}
		}
	}
	if insertAt < 0 {
		insertAt = 0
	}
	if insertAt > len(lines) {
		insertAt = len(lines)
	}
	renderIndent := indent + 2
	if isBlockScalar(value) {
		renderIndent = 0
	}
	rendered, err := renderValue(value, renderIndent)
	if err != nil {
		return nil, err
	}
	newLines := make([]string, 0, len(parts)+2)
	prefix := strings.Repeat(" ", indent) + "-"
	remaining := parts[arrayPos+1:]
	if len(remaining) == 0 {
		if value.Kind == yaml.ScalarNode || value.Style&yaml.FlowStyle != 0 {
			newLines = append(newLines, prefix+" "+rendered)
		} else {
			newLines = append(newLines, prefix)
			for _, valueLine := range strings.Split(rendered, "\n") {
				newLines = append(newLines,
					strings.Repeat(" ", indent)+valueLine)
			}
		}
	} else {
		newLines = append(newLines,
			prefix+" "+remaining[0].key+":")
		for i := 1; i < len(remaining); i++ {
			keyIndent := indent + 2*i
			newLines = append(newLines,
				strings.Repeat(" ", keyIndent)+remaining[i].key+":")
		}
		last := len(newLines) - 1
		if value.Kind == yaml.ScalarNode && !strings.Contains(rendered, "\n") {
			newLines[last] += " " + rendered
		} else {
			valueIndent := indent + 2*len(remaining)
			for _, valueLine := range strings.Split(rendered, "\n") {
				newLines = append(newLines,
					strings.Repeat(" ", valueIndent)+valueLine)
			}
		}
	}
	lines = append(lines[:insertAt], append(newLines, lines[insertAt:]...)...)
	return joinSourceLines(lines, src), nil
}

func removeNode(src []byte, parent, keyNode, value *yaml.Node) ([]byte, error) {
	lines := sourceLines(src)
	start := keyNode.Line - 1
	end := valueEndLine(lines, start, keyNode.Column-1, value)
	if start < 0 || end < start || end >= len(lines) {
		return nil, fmt.Errorf("invalid YAML source range")
	}
	lines = append(lines[:start], lines[end+1:]...)
	return joinSourceLines(lines, src), nil
}

func renderValue(node *yaml.Node, indent int) (string, error) {
	if node.Kind == yaml.ScalarNode || node.Style&yaml.FlowStyle != 0 {
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(node); err != nil {
			return "", err
		}
		_ = enc.Close()
		return strings.TrimSuffix(strings.TrimSuffix(b.String(), "\n"), "\r"), nil
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return "", err
	}
	_ = enc.Close()
	text := strings.TrimSpace(strings.ReplaceAll(b.String(), "\r\n", "\n"))
	prefix := strings.Repeat(" ", indent)
	return strings.ReplaceAll(text, "\n", "\n"+prefix), nil
}

func sourceLines(src []byte) []string {
	if len(src) == 0 {
		return nil
	}
	parts := strings.SplitAfter(string(src), "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i := range parts {
		parts[i] = strings.TrimSuffix(parts[i], "\n")
		parts[i] = strings.TrimSuffix(parts[i], "\r")
	}
	return parts
}

func joinSourceLines(lines []string, src []byte) []byte {
	ending := "\n"
	if bytes.Contains(src, []byte("\r\n")) {
		ending = "\r\n"
	}
	out := strings.Join(lines, ending)
	if len(src) == 0 || bytes.HasSuffix(src, []byte("\n")) {
		out += ending
	}
	return []byte(out)
}

func inlineComment(text string) string {
	quote := byte(0)
	escaped := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if escaped {
			escaped = false
			continue
		}
		if quote == '"' && c == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '#' && (i == 0 || text[i-1] == ' ' || text[i-1] == '\t') {
			start := i
			for start > 0 && (text[start-1] == ' ' || text[start-1] == '\t') {
				start--
			}
			return text[start:]
		}
	}
	return ""
}

func valueEndLine(lines []string, keyLine, keyIndent int,
	value *yaml.Node,
) int {
	end := maxNodeLine(value) - 1
	if !isBlockScalar(value) {
		return end
	}
	for i := keyLine + 1; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && len(line)-len(strings.TrimLeft(line, " ")) <= keyIndent {
			break
		}
		end = i
	}
	return end
}

func isBlockScalar(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode &&
		node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0
}

func maxNodeLine(node *yaml.Node) int {
	if node == nil {
		return 0
	}
	max := node.Line
	for _, child := range node.Content {
		if line := maxNodeLine(child); line > max {
			max = line
		}
	}
	return max
}
