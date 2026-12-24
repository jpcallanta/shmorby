//go:build !windows

package herdr

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestNotifyResume_SigcontNotifies(t *testing.T) {
	updates := make(chan struct{}, 1)
	stop := notifyResume(updates)
	defer stop()

	if err := syscall.Kill(os.Getpid(), syscall.SIGCONT); err != nil {
		t.Fatalf("send SIGCONT: %v", err)
	}
	select {
	case <-updates:
	case <-time.After(time.Second):
		t.Fatal("SIGCONT did not notify resume channel")
	}
}
