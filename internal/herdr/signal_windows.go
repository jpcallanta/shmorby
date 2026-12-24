//go:build windows

package herdr

// Returns a no-op stop function on Windows.
func notifyResume(chan<- struct{}) func() {
	return func() {}
}
