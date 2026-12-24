//go:build windows

package agent

import (
	"context"
	"os"
)

// Reads a file byte. Password prompt modes are unsupported on Windows.
func readFileByteWithContext(
	ctx context.Context, file *os.File,
) (byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	var b [1]byte
	n, err := file.Read(b[:])
	if n > 0 {
		return b[0], nil
	}

	return 0, err
}

// Password-prompt input flushing is unsupported on Windows.
func discardBufferedInput(*os.File) {}
