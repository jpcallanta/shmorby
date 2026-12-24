//go:build !windows

package herdr

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCommandName_RejectsDifferentPathExecutable(t *testing.T) {
	other, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("find shell executable: %v", err)
	}
	other, err = filepath.Abs(other)
	if err != nil {
		t.Fatalf("resolve shell executable: %v", err)
	}
	name := filepath.Base(other)
	pathDir := t.TempDir()
	if err := os.Symlink(other, filepath.Join(pathDir, name)); err != nil {
		t.Skipf("create executable symlink: %v", err)
	}

	originalArgs := os.Args
	os.Args = []string{filepath.Join("launch", name)}
	defer func() { os.Args = originalArgs }()
	t.Setenv("PATH", pathDir)

	if got := CommandName(); got != "" {
		t.Fatalf("CommandName = %q, want empty", got)
	}
}

func TestCommandName_ResolvesCurrentExecutable(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("Executable: %v", err)
	}
	name := filepath.Base(executable)
	pathDir := t.TempDir()
	if err := os.Symlink(executable, filepath.Join(pathDir, name)); err != nil {
		t.Skipf("create executable symlink: %v", err)
	}

	originalArgs := os.Args
	os.Args = []string{filepath.Join("launch", name)}
	defer func() { os.Args = originalArgs }()
	t.Setenv("PATH", pathDir)

	if got := CommandName(); got != name {
		t.Fatalf("CommandName = %q, want %q", got, name)
	}
}
