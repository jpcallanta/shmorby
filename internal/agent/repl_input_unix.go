//go:build !windows

package agent

import (
	"context"
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Polls a file descriptor so context cancellation can interrupt a
// blocked terminal read without consuming future input.
func readFileByteWithContext(
	ctx context.Context, file *os.File,
) (byte, error) {
	fd := int32(file.Fd())
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		fds := []unix.PollFd{{
			Fd: fd, Events: unix.POLLIN | unix.POLLHUP,
		}}
		_, err := unix.Poll(fds, 100)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if fds[0].Revents == 0 {
			continue
		}

		var b [1]byte
		n, err := file.Read(b[:])
		if n > 0 {
			return b[0], nil
		}
		if err != nil {
			return 0, err
		}
	}
}

// Discards input already buffered on a file descriptor without blocking.
func discardBufferedInput(file *os.File) {
	fd := int(file.Fd())
	for {
		fds := []unix.PollFd{{
			Fd: int32(fd), Events: unix.POLLIN | unix.POLLHUP,
		}}
		_, err := unix.Poll(fds, 0)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || fds[0].Revents == 0 {
			return
		}

		var buf [256]byte
		n, err := unix.Read(fd, buf[:])
		for i := range buf {
			buf[i] = 0
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || n == 0 {
			return
		}
	}
}
