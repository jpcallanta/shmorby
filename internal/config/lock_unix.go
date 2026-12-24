//go:build unix

package config

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func acquireConfigLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open config lock: %w", err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock config file: %w", err)
	}
	return file, nil
}

func releaseConfigLock(file *os.File) error {
	if err := unix.Flock(int(file.Fd()), unix.LOCK_UN); err != nil {
		_ = file.Close()
		return fmt.Errorf("unlock config file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close config lock: %w", err)
	}
	return nil
}
