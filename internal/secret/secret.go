// Package secret provides an out-of-band credential prompt shared by
// tools and frontends, plus validation for non-interactive sudo
// credential sources.
package secret

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Errors returned by the prompt channel.
var (
	ErrUnavailable = errors.New("secret prompt unavailable")
	ErrCanceled    = errors.New("secret prompt canceled")
)

// MaxValueBytes caps a prompt response so a paste cannot grow memory
// without bound. Sudo passwords are far smaller.
const MaxValueBytes = 1024

// Prompt describes a credential request. It never carries a secret.
type Prompt struct {
	ID      string // correlation only; never persisted
	Kind    string // "sudo_password"
	Tool    string // "sudo"
	Command string // already redacted by the caller
	Prompt  string // human prompt text
}

// Response is a frontend's answer to a Prompt.
type Response struct {
	Value []byte
	Err   error
}

// Handler asks a frontend for a credential. Implementations must not
// log, persist, or publish the value.
type Handler func(context.Context, Prompt) (Response, error)

type handlerKey struct{}

// WithHandler stores h on ctx. A nil handler leaves ctx unchanged.
func WithHandler(ctx context.Context, h Handler) context.Context {
	if h == nil {
		return ctx
	}

	return context.WithValue(ctx, handlerKey{}, h)
}

// HandlerFrom returns the handler stored on ctx, or nil.
func HandlerFrom(ctx context.Context) Handler {
	h, ok := ctx.Value(handlerKey{}).(Handler)
	if !ok {
		return nil
	}

	return h
}

// Request obtains one single-use credential from the handler on ctx.
// It returns a copy owned by the caller. Empty values are treated as
// cancellation. The context deadline and cancellation are honored.
func Request(ctx context.Context, p Prompt) ([]byte, error) {
	h := HandlerFrom(ctx)
	if h == nil {
		return nil, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("secret request: %w", err)
	}

	type result struct {
		resp Response
		err  error
	}

	ch := make(chan result)
	go func() {
		resp, err := h(ctx, p)
		select {
		case ch <- result{resp: resp, err: err}:
		case <-ctx.Done():
			Zero(resp.Value)
		}
	}()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("secret request: %w", ctx.Err())
	case r := <-ch:
		if err := ctx.Err(); err != nil {
			Zero(r.resp.Value)

			return nil, fmt.Errorf("secret request: %w", err)
		}
		if r.err != nil {
			Zero(r.resp.Value)

			return nil, r.err
		}
		if r.resp.Err != nil {
			Zero(r.resp.Value)

			return nil, r.resp.Err
		}

		val, err := validateValue(r.resp.Value)
		Zero(r.resp.Value)
		if ctxErr := ctx.Err(); ctxErr != nil {
			Zero(val)

			return nil, fmt.Errorf("secret request: %w", ctxErr)
		}

		return val, err
	}
}

// Returns a validated copy of v.
func validateValue(v []byte) ([]byte, error) {
	if len(v) == 0 {
		return nil, ErrCanceled
	}
	if len(v) > MaxValueBytes {
		return nil, fmt.Errorf(
			"secret value exceeds %d bytes", MaxValueBytes,
		)
	}
	for _, b := range v {
		if b == 0 || b == '\r' || b == '\n' {
			return nil, errors.New(
				"secret value contains a forbidden byte",
			)
		}
	}

	out := make([]byte, len(v))
	copy(out, v)

	return out, nil
}

// Zero overwrites b with zeros.
func Zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// FailureKind classifies a sudo probe or validation result.
type FailureKind int

// Sudo failure classifications.
const (
	FailureNone FailureKind = iota
	FailureNeedsPassword
	FailureAuthFailed
	FailureDenied
	FailureOther
)

var (
	deniedPatterns = []string{
		"not in the sudoers file",
		"is not allowed to execute",
		"may not run sudo",
	}
	needsPasswordPatterns = []string{
		"a password is required",
		"no askpass program specified",
		"a terminal is required",
		"no tty present",
	}
	authFailedPatterns = []string{
		"sorry, try again",
		"incorrect password",
		"authentication failure",
	}
)

// ClassifySudoFailure maps combined sudo output and exit status to a
// failure kind. Denied wins over needs-password and auth-failed. An
// unmatched error is FailureOther so callers fail closed.
func ClassifySudoFailure(out []byte, err error) FailureKind {
	if err == nil {
		return FailureNone
	}

	text := strings.ToLower(string(out))

	if containsAny(text, deniedPatterns) {
		return FailureDenied
	}
	if containsAny(text, needsPasswordPatterns) {
		return FailureNeedsPassword
	}
	if containsAny(text, authFailedPatterns) {
		return FailureAuthFailed
	}

	return FailureOther
}

// Reports whether text contains any pattern.
func containsAny(text string, patterns []string) bool {
	for _, p := range patterns {
		if strings.Contains(text, p) {
			return true
		}
	}

	return false
}
