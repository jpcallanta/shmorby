package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteTarget_PrefersConfigFlag(t *testing.T) {
	dir := t.TempDir()
	target, err := ResolveWriteTarget(WriteOptions{
		ConfigFile: filepath.Join(dir, "selected.yaml"),
		CWD:        dir,
	})
	if err != nil {
		t.Fatalf("ResolveWriteTarget() error = %v", err)
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(resolvedDir, "selected.yaml")
	if target != want {
		t.Errorf("target = %q, want %q", target, want)
	}
}

func TestWriteTarget_PrefersCwdYaml(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "shmorby.yaml")
	if err := os.WriteFile(project, []byte("provider: ollama\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := ResolveWriteTarget(WriteOptions{
		CWD: dir, UserConfigDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ResolveWriteTarget() error = %v", err)
	}
	resolved, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if target != resolved {
		t.Errorf("target = %q, want %q", target, resolved)
	}
}

func TestConfigWriter_RespectsSystemConfigOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "system.yaml")
	writer := NewConfigWriter(WriteOptions{
		File: path, SystemConfig: path,
	}, Sources{})
	if err := writer.Set("provider", []byte("openai"), false,
		path, false); err == nil {
		t.Fatal("Set() error = nil, want system config rejection")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("system config was written, stat error = %v", err)
	}
}

func TestWriteTarget_NeverWritesSystemConfig(t *testing.T) {
	target := filepath.Join(t.TempDir(), "system.yaml")
	_, err := ResolveWriteTarget(WriteOptions{File: target,
		SystemConfig: target})
	if err == nil {
		t.Fatal("ResolveWriteTarget() error = nil, want system config error")
	}
}

func TestWrite_AtomicRenamePreservesMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("provider: ollama\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigPath(path, "provider", []byte("openai"), false); err != nil {
		t.Fatalf("WriteConfigPath() error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Errorf("mode = %04o, want 0640", got)
	}
}

func TestWrite_SecretTightensModeTo0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("openai:\n  api_key: old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigPath(path, "openai.api_key", []byte("new"), true); err != nil {
		t.Fatalf("WriteConfigPath() error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode = %04o, want 0600", got)
	}
}

func TestWrite_StaleExternalEditBlocked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	initial := []byte("provider: ollama\nmodel: llama\n")
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := SnapshotFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path,
		[]byte("provider: openai\nmodel: llama\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = WriteConfigPathWithGuard(path, "provider", []byte("ollama"),
		false, &snapshot, false)
	if err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("WriteConfigPathWithGuard() error = %v, want stale error", err)
	}
}

func TestWrite_ConcurrentWritersSerialize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	initial := []byte("provider: ollama\nmodel: llama\n")
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := SnapshotFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sources := Sources{Files: []Source{snapshot}}
	options := WriteOptions{File: path}
	writers := []*ConfigWriter{
		NewConfigWriter(options, sources),
		NewConfigWriter(options, sources),
	}
	results := make(chan error, 2)
	go func() {
		results <- writers[0].Set("provider", []byte("openai"), false,
			path, false)
	}()
	go func() {
		results <- writers[1].Set("model", []byte("mistral"), false,
			path, false)
	}()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("concurrent write: %v", err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "provider: openai\nmodel: mistral\n" {
		t.Errorf("written file = %q, want both updates", data)
	}
}

func TestWrite_StaleUnrelatedEditPreserved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	initial := []byte("provider: ollama\nmodel: llama\n")
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := SnapshotFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path,
		[]byte("provider: ollama\nmodel: mistral\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigPathWithGuard(path, "provider", []byte("openai"),
		false, &snapshot, false); err != nil {
		t.Fatalf("WriteConfigPathWithGuard() error = %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "provider: openai\nmodel: mistral\n" {
		t.Errorf("written file = %q, want unrelated edit preserved", data)
	}
}
