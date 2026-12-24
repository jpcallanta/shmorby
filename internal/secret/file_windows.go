//go:build windows

package secret

import "os"

// Opens a password file; Windows has no O_NOFOLLOW.
func openPasswordFile(path string) (*os.File, error) {
	return os.Open(path)
}

// Windows has no Unix ownership or mode checks.
func checkPasswordFileMode(os.FileInfo, string) error { return nil }

// Windows has no Unix ownership or mode checks.
func checkPasswordFileOwner(os.FileInfo, string) error { return nil }

// Password credential modes are unsupported on Windows.
func checkAskpassPermissions(os.FileInfo, string) error {
	return &unsupportedError{}
}

type unsupportedError struct{}

func (*unsupportedError) Error() string {
	return "askpass helpers are not supported on Windows"
}
