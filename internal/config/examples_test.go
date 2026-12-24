package config

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestExamples_DocumentConfigSchema(t *testing.T) {
	// These password-source keys are platform-specific on Windows.
	windowsPlatformKeys := map[string]struct{}{
		"tools.sudo.password_file": {},
		"tools.sudo.askpass":       {},
	}
	paths := configYAMLTagPaths(reflect.TypeOf(Config{}))
	for path := range windowsPlatformKeys {
		if !containsPath(paths, path) {
			t.Fatalf("stale Windows platform key %q", path)
		}
	}

	examples := []struct {
		name    string
		windows bool
	}{
		{name: "shmorby.yaml"},
		{name: "shmorby.windows.yaml", windows: true},
	}

	for _, example := range examples {
		t.Run(example.name, func(t *testing.T) {
			path := filepath.Join("..", "..", "examples", example.name)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read example: %v", err)
			}
			if err := ValidateFile(path); err != nil {
				t.Fatalf("example does not validate: %v", err)
			}

			live := exampleYAMLPaths(string(data), false)
			documented := exampleYAMLPaths(string(data), true)
			for _, fieldPath := range paths {
				if example.windows {
					if _, ok := windowsPlatformKeys[fieldPath]; ok {
						if pathIsDocumented(live, fieldPath) {
							continue
						}
						if !pathIsDocumented(documented, fieldPath) {
							t.Errorf(
								"Windows platform key %q must be documented in a comment",
								fieldPath,
							)
						}
						continue
					}
				}

				if !pathIsDocumented(documented, fieldPath) {
					t.Errorf("missing documented config path %q", fieldPath)
				}
			}
		})
	}
}

// Returns the sorted dotted paths for every Config yaml tag.
func configYAMLTagPaths(t reflect.Type) []string {
	paths := make(map[string]struct{})
	walkConfigYAMLType(t, "", paths)

	out := make([]string, 0, len(paths))
	for path := range paths {
		out = append(out, path)
	}
	sort.Strings(out)

	return out
}

// Collects yaml tag paths for the struct and its nested values.
func walkConfigYAMLType(
	t reflect.Type, prefix string, paths map[string]struct{},
) {
	t = indirectType(t)
	if t.Kind() != reflect.Struct {
		return
	}

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}

		tag := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}

		path := tag
		if prefix != "" {
			path = prefix + "." + tag
		}
		paths[path] = struct{}{}
		walkConfigYAMLValue(field.Type, path, paths)
	}
}

// Collects yaml tag paths for struct, slice, and map field types.
func walkConfigYAMLValue(
	t reflect.Type, prefix string, paths map[string]struct{},
) {
	t = indirectType(t)
	switch t.Kind() {
	case reflect.Struct:
		walkConfigYAMLType(t, prefix, paths)
	case reflect.Slice, reflect.Array:
		elem := indirectType(t.Elem())
		if elem.Kind() == reflect.Struct {
			itemPath := prefix + "[]"
			paths[itemPath] = struct{}{}
			walkConfigYAMLType(elem, itemPath, paths)
		}
	case reflect.Map:
		elem := indirectType(t.Elem())
		if elem.Kind() == reflect.Struct {
			itemPath := prefix + "." + mapKeyPlaceholder(prefix)
			paths[itemPath] = struct{}{}
			walkConfigYAMLType(elem, itemPath, paths)
		}
	}
}

// Returns the element type for t, dereferencing pointers.
func indirectType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// Map entries use placeholders so examples can use concrete names.
func mapKeyPlaceholder(path string) string {
	switch path {
	case "models":
		return "<id>"
	case "mcp.servers":
		return "<name>"
	default:
		return "<key>"
	}
}

// Tracks nested paths in active YAML and commented example snippets.
func exampleYAMLPaths(source string, includeComments bool) map[string]struct{} {
	paths := make(map[string]struct{})
	var parents []exampleYAMLParent

	for _, line := range strings.Split(source, "\n") {
		code, indent, ok := exampleYAMLKeyLine(line, includeComments)
		if !ok {
			continue
		}

		for len(parents) > 0 && parents[len(parents)-1].indent >= indent {
			parents = parents[:len(parents)-1]
		}

		parent := ""
		if len(parents) > 0 {
			parent = parents[len(parents)-1].path
		}

		if strings.HasPrefix(code, "- ") {
			itemPath := parent + "[]"
			paths[itemPath] = struct{}{}
			parents = append(parents, exampleYAMLParent{
				indent: indent,
				path:   itemPath,
			})
			parent = itemPath
			code = strings.TrimSpace(strings.TrimPrefix(code, "- "))
		}

		key, value, ok := strings.Cut(code, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		path := key
		if parent != "" {
			path = parent + "." + key
		}
		paths[path] = struct{}{}

		if strings.TrimSpace(value) == "" ||
			strings.HasPrefix(strings.TrimSpace(value), "#") {
			parents = append(parents, exampleYAMLParent{
				indent: indent,
				path:   path,
			})
		}
	}

	return paths
}

type exampleYAMLParent struct {
	indent int
	path   string
}

// Parses one YAML key line and skips non-key comments and values.
func exampleYAMLKeyLine(
	line string, includeComments bool,
) (code string, indent int, ok bool) {
	leading := len(line) - len(strings.TrimLeft(line, " \t"))
	code = strings.TrimLeft(line, " \t")
	if code == "" {
		return "", 0, false
	}

	if strings.HasPrefix(code, "#") {
		if !includeComments {
			return "", 0, false
		}
		code = strings.TrimPrefix(code, "#")
		if strings.HasPrefix(code, " ") {
			code = code[1:]
		}
		commentIndent := len(code) - len(strings.TrimLeft(code, " \t"))
		indent = leading + commentIndent
	} else {
		indent = leading
	}

	code = strings.TrimSpace(code)
	keyLine := strings.TrimSpace(strings.TrimPrefix(code, "- "))
	key, _, ok := strings.Cut(keyLine, ":")
	if !ok || key == "" {
		return "", 0, false
	}
	for _, r := range key {
		if !(r >= 'a' && r <= 'z') &&
			!(r >= 'A' && r <= 'Z') &&
			!(r >= '0' && r <= '9') &&
			r != '_' && r != '-' && r != '.' &&
			r != '<' && r != '>' {
			return "", 0, false
		}
	}

	return code, indent, true
}

// Reports whether any parsed path matches the wanted dotted path.
func pathIsDocumented(paths map[string]struct{}, want string) bool {
	wantParts := strings.Split(want, ".")
	for path := range paths {
		if matchYAMLPath(wantParts, strings.Split(path, ".")) {
			return true
		}
	}

	return false
}

// Dynamic keys may contain dots, so a placeholder can match multiple parts.
func matchYAMLPath(want, got []string) bool {
	if len(want) == 0 || len(got) == 0 {
		return len(want) == 0 && len(got) == 0
	}

	if strings.HasPrefix(want[0], "<") &&
		strings.HasSuffix(want[0], ">") {
		for end := 1; end <= len(got); end++ {
			if matchYAMLPath(want[1:], got[end:]) {
				return true
			}
		}
		return false
	}

	return want[0] == got[0] && matchYAMLPath(want[1:], got[1:])
}

// Reports whether paths contains want.
func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}
