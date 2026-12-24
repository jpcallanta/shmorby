package secret

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MaxPasswordFileBytes caps password file reads. Files larger than
// this are rejected rather than truncated.
const MaxPasswordFileBytes = 4 << 10

// ValidatePasswordFile checks path without reading the credential.
// It requires a regular, non-symlink file owned by the current user
// with no group or other permission bits.
func ValidatePasswordFile(path string) error {
	f, err := openValidatedPasswordFile(path)
	if err != nil {
		return err
	}
	f.Close()

	return nil
}

// Opens and validates a password file. Metadata is checked on the
// open descriptor so a path swap cannot bypass the rules.
func openValidatedPasswordFile(path string) (*os.File, error) {
	if path == "" {
		return nil, errors.New("password file path is empty")
	}

	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("password file: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("password file is a symlink: %s", path)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf(
			"password file is not a regular file: %s", path,
		)
	}
	if fi.Size() > MaxPasswordFileBytes {
		return nil, fmt.Errorf(
			"password file exceeds %d bytes: %s",
			MaxPasswordFileBytes, path,
		)
	}

	f, err := openPasswordFile(path)
	if err != nil {
		return nil, fmt.Errorf("password file: %w", err)
	}

	st, err := f.Stat()
	if err != nil {
		f.Close()

		return nil, fmt.Errorf("stat password file: %w", err)
	}
	if !st.Mode().IsRegular() {
		f.Close()

		return nil, fmt.Errorf(
			"password file is not a regular file: %s", path,
		)
	}
	if st.Size() > MaxPasswordFileBytes {
		f.Close()

		return nil, fmt.Errorf(
			"password file exceeds %d bytes: %s",
			MaxPasswordFileBytes, path,
		)
	}
	if err := checkPasswordFileOwner(st, path); err != nil {
		f.Close()

		return nil, err
	}
	if err := checkPasswordFileMode(st, path); err != nil {
		f.Close()

		return nil, err
	}

	return f, nil
}

// ReadPasswordFile reads and validates a password file. The caller
// owns the returned slice and should zero it after use. Exactly one
// trailing newline (LF or CRLF) is stripped; other bytes, including
// spaces, are preserved.
func ReadPasswordFile(path string) ([]byte, error) {
	f, err := openValidatedPasswordFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(
		f, MaxPasswordFileBytes+1,
	))
	if err != nil {
		return nil, fmt.Errorf("read password file: %w", err)
	}
	if len(data) > MaxPasswordFileBytes {
		Zero(data)

		return nil, fmt.Errorf(
			"password file exceeds %d bytes: %s",
			MaxPasswordFileBytes, path,
		)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		Zero(data)

		return nil, fmt.Errorf(
			"password file contains NUL bytes: %s", path,
		)
	}

	trimmed := TrimOneNewline(data)
	if len(trimmed) == 0 {
		Zero(data)

		return nil, fmt.Errorf("password file is empty: %s", path)
	}

	out := make([]byte, len(trimmed))
	copy(out, trimmed)
	Zero(data)

	return out, nil
}

// TrimOneNewline strips one trailing LF or CRLF. A lone CR is
// preserved.
func TrimOneNewline(b []byte) []byte {
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
		if len(b) > 0 && b[len(b)-1] == '\r' {
			b = b[:len(b)-1]
		}
	}

	return b
}

// ValidateAskpass validates an askpass helper and returns the path
// sudo should receive. An empty path falls back to SUDO_ASKPASS.
func ValidateAskpass(path string) (string, error) {
	if strings.ContainsRune(path, 0) {
		return "", errors.New("askpass helper path contains NUL")
	}
	if path == "" {
		path = os.Getenv("SUDO_ASKPASS")
	}
	if path == "" {
		return "", errors.New(
			"askpass helper is not configured; " +
				"set tools.sudo.askpass",
		)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf(
			"askpass helper must be an absolute path: %s", path,
		)
	}

	fi, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("askpass helper: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf(
			"askpass helper must not be a symlink: %s", path,
		)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf(
			"askpass helper is not a regular file: %s", path,
		)
	}
	if err := checkAskpassPermissions(fi, path); err != nil {
		return "", err
	}

	return path, nil
}
