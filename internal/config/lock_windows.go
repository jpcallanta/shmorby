//go:build windows

package config

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func acquireConfigLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open config lock: %w", err)
	}
	const allBytes = ^uint32(0)
	if err := windows.LockFileEx(windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK, 0, allBytes, allBytes,
		new(windows.Overlapped)); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock config file: %w", err)
	}
	return file, nil
}

func releaseConfigLock(file *os.File) error {
	const allBytes = ^uint32(0)
	if err := windows.UnlockFileEx(windows.Handle(file.Fd()), 0,
		allBytes, allBytes, new(windows.Overlapped)); err != nil {
		_ = file.Close()
		return fmt.Errorf("unlock config file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close config lock: %w", err)
	}
	return nil
}
