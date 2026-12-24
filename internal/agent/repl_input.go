package agent

import (
	"context"
	"io"
	"os"
)

// Reads one byte from a source, polling file descriptors when a
// context is provided so terminal prompts can honor cancellation.
func readInputSource(ctx context.Context, source io.Reader) (byte, error) {
	if f, ok := source.(*os.File); ok && ctx != nil {
		return readFileByteWithContext(ctx, f)
	}

	var b [1]byte
	n, err := source.Read(b[:])
	if n > 0 {
		return b[0], nil
	}
	if err != nil {
		return 0, err
	}

	return 0, nil
}
