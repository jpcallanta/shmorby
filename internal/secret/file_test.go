//go:build !windows

package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePasswordFile creates a file with the given mode.
func writePasswordFile(t *testing.T, mode os.FileMode, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "sudo-pass")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write password file: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod password file: %v", err)
	}

	return path
}

// TestReadPasswordFile_Valid0600 checks a valid file is read.
func TestReadPasswordFile_Valid0600(t *testing.T) {
	path := writePasswordFile(t, 0o600, "pa ss word\n")
	val, err := ReadPasswordFile(path)
	if err != nil {
		t.Fatalf("ReadPasswordFile: %v", err)
	}
	if string(val) != "pa ss word" {
		t.Errorf("want spaces preserved, got %q", val)
	}
	Zero(val)
}

// TestReadPasswordFile_Valid0400 checks read-only files are accepted.
func TestReadPasswordFile_Valid0400(t *testing.T) {
	path := writePasswordFile(t, 0o400, "hunter2\n")
	if _, err := ReadPasswordFile(path); err != nil {
		t.Fatalf("ReadPasswordFile: %v", err)
	}
}

// TestReadPasswordFile_CRLF checks one trailing CRLF is stripped.
func TestReadPasswordFile_CRLF(t *testing.T) {
	path := writePasswordFile(t, 0o600, "hunter2\r\n")
	val, err := ReadPasswordFile(path)
	if err != nil {
		t.Fatalf("ReadPasswordFile: %v", err)
	}
	if string(val) != "hunter2" {
		t.Errorf("want hunter2, got %q", val)
	}
}

// TestReadPasswordFile_RejectsGroupAccess checks 0644 is rejected.
func TestReadPasswordFile_RejectsGroupAccess(t *testing.T) {
	path := writePasswordFile(t, 0o644, "hunter2\n")
	_, err := ReadPasswordFile(path)
	if err == nil {
		t.Fatal("want error for 0644 file")
	}
	if !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("want actionable chmod hint, got %v", err)
	}
}

// TestReadPasswordFile_RejectsSymlink checks symlinks are rejected.
func TestReadPasswordFile_RejectsSymlink(t *testing.T) {
	target := writePasswordFile(t, 0o600, "hunter2\n")
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	_, err := ReadPasswordFile(link)
	if err == nil {
		t.Fatal("want error for symlink")
	}
}

// TestReadPasswordFile_RejectsOversize checks the 4 KiB cap.
func TestReadPasswordFile_RejectsOversize(t *testing.T) {
	path := writePasswordFile(t, 0o600,
		strings.Repeat("x", MaxPasswordFileBytes+1))
	_, err := ReadPasswordFile(path)
	if err == nil {
		t.Fatal("want error for oversize file")
	}
}

// TestReadPasswordFile_RejectsNUL checks NUL bytes are rejected.
func TestReadPasswordFile_RejectsNUL(t *testing.T) {
	path := writePasswordFile(t, 0o600, "hunter\x002\n")
	_, err := ReadPasswordFile(path)
	if err == nil {
		t.Fatal("want error for NUL byte")
	}
}

// TestReadPasswordFile_Missing checks missing files fail actionably.
func TestReadPasswordFile_Missing(t *testing.T) {
	_, err := ReadPasswordFile(
		filepath.Join(t.TempDir(), "missing"),
	)
	if err == nil {
		t.Fatal("want error for missing file")
	}
}

// TestValidateAskpass_Valid checks an executable helper is accepted.
func TestValidateAskpass_Valid(t *testing.T) {
	path := writePasswordFile(t, 0o700, "#!/bin/sh\n")
	got, err := ValidateAskpass(path)
	if err != nil {
		t.Fatalf("ValidateAskpass: %v", err)
	}
	if got != path {
		t.Errorf("want %q, got %q", path, got)
	}
}

// TestValidateAskpass_NotExecutable checks the executable bit.
func TestValidateAskpass_NotExecutable(t *testing.T) {
	path := writePasswordFile(t, 0o600, "#!/bin/sh\n")
	_, err := ValidateAskpass(path)
	if err == nil {
		t.Fatal("want error for non-executable helper")
	}
	if !strings.Contains(err.Error(), "not executable") {
		t.Errorf("want executable error, got %v", err)
	}
}

// TestValidateAskpass_Writable checks group/other write is rejected.
func TestValidateAskpass_Writable(t *testing.T) {
	path := writePasswordFile(t, 0o722, "#!/bin/sh\n")
	_, err := ValidateAskpass(path)
	if err == nil {
		t.Fatal("want error for writable helper")
	}
}

// TestValidateAskpass_Relative checks relative paths are rejected.
func TestValidateAskpass_Relative(t *testing.T) {
	_, err := ValidateAskpass("helper.sh")
	if err == nil {
		t.Fatal("want error for relative path")
	}
}

// TestValidateAskpass_EnvFallback checks SUDO_ASKPASS is used when
// the configured path is empty.
func TestValidateAskpass_EnvFallback(t *testing.T) {
	path := writePasswordFile(t, 0o700, "#!/bin/sh\n")
	t.Setenv("SUDO_ASKPASS", path)

	got, err := ValidateAskpass("")
	if err != nil {
		t.Fatalf("ValidateAskpass: %v", err)
	}
	if got != path {
		t.Errorf("want %q, got %q", path, got)
	}
}

// TestValidateAskpass_Missing checks an unconfigured helper fails.
func TestValidateAskpass_Missing(t *testing.T) {
	t.Setenv("SUDO_ASKPASS", "")
	_, err := ValidateAskpass("")
	if err == nil {
		t.Fatal("want error for missing helper")
	}
}

// TestReadPasswordFile_LoneCRPreserved checks only LF and CRLF are
// stripped.
func TestReadPasswordFile_LoneCRPreserved(t *testing.T) {
	path := writePasswordFile(t, 0o600, "hunter2\r")
	val, err := ReadPasswordFile(path)
	if err != nil {
		t.Fatalf("ReadPasswordFile: %v", err)
	}
	if string(val) != "hunter2\r" {
		t.Errorf("want lone CR preserved, got %q", val)
	}
}
