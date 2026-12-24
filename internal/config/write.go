package config

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
	"shmorby/internal/util"
	"shmorby/internal/xdg"
)

var ErrConfigWriteUnavailable = errors.New("config write unavailable")

// WriteOptions selects the YAML file receiving a persisted config update.
type WriteOptions struct {
	ConfigFile    string
	SystemConfig  string
	UserConfigDir string
	CWD           string
	File          string
}

// Source describes a configuration file read while loading configuration.
type Source struct {
	Path   string
	Exists bool
	SHA256 [sha256.Size]byte
	Raw    []byte
}

// Sources contains the file layers that contributed to configuration.
type Sources struct {
	Files []Source
}

// LoadWithSources loads configuration and returns snapshots of its file layers.
func LoadWithSources(opts LoadOptions) (Config, Sources, error) {
	cfg, err := Load(opts)
	if err != nil {
		return Config{}, Sources{}, err
	}
	systemPath := filepath.Join(xdg.SystemConfigDir(), "config.yaml")
	if opts.SystemConfig != "" {
		systemPath = opts.SystemConfig
	}
	paths := []string{systemPath, userConfigPath(opts.UserConfigDir)}
	if opts.ConfigFile != "" {
		paths = append(paths, opts.ConfigFile)
	}
	paths = append(paths, "./shmorby.yaml")
	var sources Sources
	for _, path := range paths {
		data, readErr := util.ReadFileLimited(path, 0)
		if readErr != nil {
			if os.IsNotExist(readErr) {
				sources.Files = append(sources.Files, Source{Path: path})
				continue
			}
			return Config{}, Sources{}, fmt.Errorf("read config source %s: %w",
				path, readErr)
		}
		sources.Files = append(sources.Files, Source{
			Path: path, Exists: true, SHA256: sha256.Sum256(data),
			Raw: append([]byte(nil), data...),
		})
	}
	return cfg, sources, nil
}

// ResolveWriteTarget selects the highest-precedence writable config file.
func ResolveWriteTarget(opts WriteOptions) (string, error) {
	var path string
	switch {
	case opts.File != "":
		path = opts.File
	case opts.ConfigFile != "":
		path = opts.ConfigFile
	default:
		cwd := opts.CWD
		if cwd == "" {
			var err error
			cwd, err = os.Getwd()
			if err != nil {
				return "", fmt.Errorf("get current directory: %w", err)
			}
		}
		projectPath := filepath.Join(cwd, "shmorby.yaml")
		if _, err := os.Stat(projectPath); err == nil {
			path = projectPath
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("stat project config: %w", err)
		}
	}
	if path == "" {
		path = userConfigPath(opts.UserConfigDir)
	}
	path, err := canonicalConfigPath(path)
	if err != nil {
		return "", err
	}
	systemConfig := opts.SystemConfig
	if systemConfig == "" {
		systemConfig = filepath.Join(xdg.SystemConfigDir(), "config.yaml")
	}
	systemPath, err := canonicalConfigPath(systemConfig)
	if err != nil {
		return "", fmt.Errorf("resolve system config path: %w", err)
	}
	if samePath(path, systemPath) {
		return "", fmt.Errorf("system config is read-only")
	}
	return path, nil
}

// WriteConfigPath patches one YAML path and atomically writes the file.
func WriteConfigPath(path, key string, value []byte, secret bool) error {
	return WriteConfigPathWithGuard(path, key, value, secret, nil, false)
}

// WriteConfigPathWithGuard rejects stale changes to the target key unless forced.
func WriteConfigPathWithGuard(path, key string, value []byte, secret bool,
	expected *Source, force bool,
) error {
	return writeConfigPathWithSystem(
		path, key, value, secret, expected, force, "",
	)
}

func writeConfigPathWithSystem(path, key string, value []byte, secret bool,
	expected *Source, force bool, systemConfig string,
) error {
	path, err := canonicalConfigPath(path)
	if err != nil {
		return err
	}
	if err := rejectSystemConfig(path, systemConfig); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	lock, err := acquireConfigLock(path + ".lock")
	if err != nil {
		return err
	}
	defer releaseConfigLock(lock)

	var original []byte
	mode := os.FileMode(0o600)
	info, err := os.Stat(path)
	exists := err == nil
	if err == nil {
		if info.Mode().Perm()&0o222 == 0 {
			return fmt.Errorf("config target %s is read-only", path)
		}
		original, err = util.ReadFileLimited(path, 0)
		if err != nil {
			return fmt.Errorf("read config target %s: %w", path, err)
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat config target %s: %w", path, err)
	}
	if expected != nil && !force {
		if err := checkStaleValue(original, exists, *expected, key); err != nil {
			return err
		}
	}
	if secret {
		mode = 0o600
	}
	if len(original) == 0 {
		original = []byte("# Shmorby runtime configuration\n")
	}
	patched, err := SetPath(original, key, value)
	if err != nil {
		return fmt.Errorf("patch config %s: %w", path, err)
	}
	var parsed yaml.Node
	if err := yaml.Unmarshal(patched, &parsed); err != nil {
		return fmt.Errorf("validate patched YAML: %w", err)
	}
	if err := atomicConfigWrite(path, patched, mode); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

// UnsetConfigPath removes one YAML path and atomically writes the file.
func UnsetConfigPath(path, key string) (bool, error) {
	return UnsetConfigPathWithGuard(path, key, nil, false)
}

// UnsetConfigPathWithGuard removes one path unless its disk value is stale.
func UnsetConfigPathWithGuard(path, key string, expected *Source,
	force bool,
) (bool, error) {
	return unsetConfigPathWithSystem(path, key, expected, force, "")
}

func unsetConfigPathWithSystem(path, key string, expected *Source,
	force bool, systemConfig string,
) (bool, error) {
	path, err := canonicalConfigPath(path)
	if err != nil {
		return false, err
	}
	if err := rejectSystemConfig(path, systemConfig); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, fmt.Errorf("create config directory: %w", err)
	}
	lock, err := acquireConfigLock(path + ".lock")
	if err != nil {
		return false, err
	}
	defer releaseConfigLock(lock)
	original, err := util.ReadFileLimited(path, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read config target %s: %w", path, err)
	}
	if expected != nil && !force {
		if err := checkStaleValue(original, true, *expected, key); err != nil {
			return false, err
		}
	}
	patched, err := UnsetPath(original, key)
	if err != nil {
		return false, fmt.Errorf("patch config %s: %w", path, err)
	}
	if bytes.Equal(original, patched) {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("stat config target %s: %w", path, err)
	}
	if info.Mode().Perm()&0o222 == 0 {
		return false, fmt.Errorf("config target %s is read-only", path)
	}
	if err := atomicConfigWrite(path, patched, info.Mode().Perm()); err != nil {
		return false, fmt.Errorf("write config %s: %w", path, err)
	}
	return true, nil
}

// ConfigWriter serializes writes and tracks the loaded file snapshots.
type ConfigWriter struct {
	mu      sync.Mutex
	options WriteOptions
	sources map[string]Source
}

// NewConfigWriter creates a writer seeded with the loaded config sources.
func NewConfigWriter(options WriteOptions, sources Sources) *ConfigWriter {
	writer := &ConfigWriter{
		options: options,
		sources: make(map[string]Source, len(sources.Files)),
	}
	for _, source := range sources.Files {
		path, err := canonicalConfigPath(source.Path)
		if err == nil {
			source.Path = path
			writer.sources[path] = source
		}
	}
	return writer
}

// ValidateSet checks a planned patch before a live value is applied.
func (w *ConfigWriter) ValidateSet(path string, value []byte, file string,
	force bool,
) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	target, expected, err := w.validationTarget(file)
	if err != nil {
		return err
	}
	lock, err := acquireConfigLock(target + ".lock")
	if err != nil {
		return errors.Join(ErrConfigWriteUnavailable,
			fmt.Errorf("acquire config lock: %w", err))
	}
	defer releaseConfigLock(lock)
	original, err := util.ReadFileLimited(target, 0)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return errors.Join(ErrConfigWriteUnavailable,
			fmt.Errorf("read config target: %w", err))
	}
	if expected != nil && !force {
		if err := checkStaleValue(original, exists, *expected, path); err != nil {
			return err
		}
	}
	if len(original) == 0 {
		original = []byte("# Shmorby runtime configuration\n")
	}
	_, err = SetPath(original, path, value)
	return err
}

// ValidateUnset checks a planned removal before a live value is changed.
func (w *ConfigWriter) ValidateUnset(path, file string, force bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	target, expected, err := w.validationTarget(file)
	if err != nil {
		return err
	}
	lock, err := acquireConfigLock(target + ".lock")
	if err != nil {
		return errors.Join(ErrConfigWriteUnavailable,
			fmt.Errorf("acquire config lock: %w", err))
	}
	defer releaseConfigLock(lock)
	original, err := util.ReadFileLimited(target, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errors.Join(ErrConfigWriteUnavailable,
			fmt.Errorf("read config target: %w", err))
	}
	if expected != nil && !force {
		if err := checkStaleValue(original, true, *expected, path); err != nil {
			return err
		}
	}
	_, err = UnsetPath(original, path)
	return err
}

// Set patches and saves one path, checking for a conflicting external edit.
func (w *ConfigWriter) Set(path string, value []byte, secret bool,
	file string, force bool,
) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	target, expected, err := w.targetSnapshot(file)
	if err != nil {
		return err
	}
	if err := writeConfigPathWithSystem(
		target, path, value, secret, expected, force,
		w.options.SystemConfig,
	); err != nil {
		return err
	}
	w.refreshSnapshot(target)
	return nil
}

// Unset removes one path, checking for a conflicting external edit.
func (w *ConfigWriter) Unset(path, file string, force bool) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	target, expected, err := w.targetSnapshot(file)
	if err != nil {
		return false, err
	}
	changed, err := unsetConfigPathWithSystem(
		target, path, expected, force, w.options.SystemConfig,
	)
	if err != nil {
		return false, err
	}
	if changed {
		w.refreshSnapshot(target)
	}
	return changed, nil
}

func (w *ConfigWriter) validationTarget(file string) (string, *Source, error) {
	options := w.options
	options.File = file
	target, err := ResolveWriteTarget(options)
	if err != nil {
		return "", nil, err
	}
	if source, ok := w.sources[target]; ok {
		copy := source
		return target, &copy, nil
	}
	snapshot, err := SnapshotFile(target)
	if err != nil {
		return target, nil, errors.Join(
			ErrConfigWriteUnavailable,
			fmt.Errorf("snapshot config target: %w", err),
		)
	}
	w.sources[target] = snapshot
	copy := snapshot
	return target, &copy, nil
}

func (w *ConfigWriter) targetSnapshot(file string) (string, *Source, error) {
	target, expected, err := w.validationTarget(file)
	if err != nil {
		return "", nil, err
	}
	if expected != nil {
		return target, expected, nil
	}
	snapshot, err := SnapshotFile(target)
	if err != nil {
		return "", nil, err
	}
	w.sources[target] = snapshot
	copy := snapshot
	return target, &copy, nil
}

func (w *ConfigWriter) refreshSnapshot(path string) {
	if source, err := SnapshotFile(path); err == nil {
		w.sources[path] = source
	}
}

// SnapshotFile returns the current contents and digest of a config path.
func SnapshotFile(path string) (Source, error) {
	path, err := canonicalConfigPath(path)
	if err != nil {
		return Source{}, err
	}
	data, err := util.ReadFileLimited(path, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return Source{Path: path}, nil
		}
		return Source{}, fmt.Errorf("read config source %s: %w", path, err)
	}
	return Source{
		Path: path, Exists: true, SHA256: sha256.Sum256(data),
		Raw: append([]byte(nil), data...),
	}, nil
}

func canonicalConfigPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve config path: %w", err)
	}
	resolved, resolveErr := filepath.EvalSymlinks(absolute)
	if resolveErr == nil {
		return resolved, nil
	}
	info, statErr := os.Lstat(absolute)
	if statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("resolve config symlink: %w", resolveErr)
	}
	if statErr != nil && !os.IsNotExist(statErr) {
		return "", fmt.Errorf("stat config path: %w", statErr)
	}
	parent, parentErr := filepath.EvalSymlinks(filepath.Dir(absolute))
	if parentErr == nil {
		return filepath.Join(parent, filepath.Base(absolute)), nil
	}
	if !os.IsNotExist(parentErr) {
		return "", fmt.Errorf("resolve config directory: %w", parentErr)
	}
	return absolute, nil
}

func checkStaleValue(current []byte, exists bool, expected Source,
	path string,
) error {
	if exists == expected.Exists && (!exists ||
		sha256.Sum256(current) == expected.SHA256) {
		return nil
	}
	expectedValue, _, expectedSet, err := ReadYAMLPath(expected.Raw, path)
	if err != nil {
		return fmt.Errorf("read loaded config value: %w", err)
	}
	currentValue, _, currentSet, err := ReadYAMLPath(current, path)
	if err != nil {
		return fmt.Errorf("read config value from disk: %w", err)
	}
	if expectedSet != currentSet ||
		(expectedSet && !reflect.DeepEqual(expectedValue, currentValue)) {
		return fmt.Errorf(
			"config changed on disk since load; re-run with --force or edit manually",
		)
	}
	return nil
}

func rejectSystemConfig(path, systemConfig string) error {
	if systemConfig == "" {
		systemConfig = filepath.Join(xdg.SystemConfigDir(), "config.yaml")
	}
	systemPath, err := canonicalConfigPath(systemConfig)
	if err != nil {
		return fmt.Errorf("resolve system config path: %w", err)
	}
	if samePath(path, systemPath) {
		return fmt.Errorf("system config is read-only")
	}
	return nil
}

func samePath(a, b string) bool {
	if strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return true
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
