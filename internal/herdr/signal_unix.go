//go:build !windows

package herdr

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// Returns a stop function after registering SIGCONT notifications.
func notifyResume(ch chan<- struct{}) func() {
	signals := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(signals, syscall.SIGCONT)
	go func() {
		for {
			select {
			case <-signals:
				select {
				case ch <- struct{}{}:
				default:
				}
			case <-done:
				return
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			signal.Stop(signals)
			close(done)
		})
	}
}
