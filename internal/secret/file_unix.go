//go:build !windows

package secret

import (
	"fmt"
	"os"
	"syscall"
)

// Opens a password file without following a final symlink.
func openPasswordFile(path string) (*os.File, error) {
	return os.OpenFile(
		path, os.O_RDONLY|syscall.O_NOFOLLOW, 0,
	)
}

// Rejects group or other permission bits.
func checkPasswordFileMode(fi os.FileInfo, path string) error {
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf(
			"password file must not grant group or other "+
				"access (run: chmod 600 %s)", path,
		)
	}

	return nil
}

// Requires ownership by the current user.
func checkPasswordFileOwner(fi os.FileInfo, path string) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf(
			"password file owner cannot be verified: %s", path,
		)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf(
			"password file must be owned by the current user: %s",
			path,
		)
	}

	return nil
}

// Requires a regular executable not writable by group or other, owned
// by the current user or root.
func checkAskpassPermissions(fi os.FileInfo, path string) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf(
			"askpass helper owner cannot be verified: %s", path,
		)
	}
	uid := int(st.Uid)
	if uid != os.Getuid() && uid != 0 {
		return fmt.Errorf(
			"askpass helper must be owned by the current user "+
				"or root: %s", path,
		)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf(
			"askpass helper is writable by group or other: %s",
			path,
		)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf(
			"askpass helper is not executable: %s", path,
		)
	}

	return nil
}
