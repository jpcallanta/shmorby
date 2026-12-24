package secret

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// TestRequest_NoHandler_ReturnsUnavailable checks fail-closed behavior.
func TestRequest_NoHandler_ReturnsUnavailable(t *testing.T) {
	_, err := Request(context.Background(), Prompt{Kind: "sudo_password"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
}

// TestRequest_HandlerReceivesPrompt checks the request is passed through.
func TestRequest_HandlerReceivesPrompt(t *testing.T) {
	var got Prompt
	ctx := WithHandler(context.Background(), func(
		_ context.Context, p Prompt,
	) (Response, error) {
		got = p

		return Response{Value: []byte("hunter2")}, nil
	})

	val, err := Request(ctx, Prompt{
		ID: "1", Kind: "sudo_password", Tool: "sudo",
		Command: "systemctl restart nginx", Prompt: "sudo password: ",
	})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if string(val) != "hunter2" {
		t.Errorf("want hunter2, got %q", val)
	}
	if got.Kind != "sudo_password" || got.Tool != "sudo" {
		t.Errorf("prompt not passed through: %+v", got)
	}
}

// TestRequest_HandlerError_Returned checks handler errors propagate.
func TestRequest_HandlerError_Returned(t *testing.T) {
	want := errors.New("boom")
	ctx := WithHandler(context.Background(), func(
		context.Context, Prompt,
	) (Response, error) {
		return Response{}, want
	})

	_, err := Request(ctx, Prompt{})
	if !errors.Is(err, want) {
		t.Fatalf("want %v, got %v", want, err)
	}
}

// TestRequest_EmptyValue_ReturnsCanceled checks empty responses cancel.
func TestRequest_EmptyValue_ReturnsCanceled(t *testing.T) {
	ctx := WithHandler(context.Background(), func(
		context.Context, Prompt,
	) (Response, error) {
		return Response{Value: []byte{}}, nil
	})

	_, err := Request(ctx, Prompt{})
	if !errors.Is(err, ErrCanceled) {
		t.Fatalf("want ErrCanceled, got %v", err)
	}
}

// TestRequest_Oversize_ReturnsError checks the 1024-byte limit.
func TestRequest_Oversize_ReturnsError(t *testing.T) {
	ctx := WithHandler(context.Background(), func(
		context.Context, Prompt,
	) (Response, error) {
		return Response{Value: make([]byte, MaxValueBytes+1)}, nil
	})

	_, err := Request(ctx, Prompt{})
	if err == nil {
		t.Fatal("want error for oversize value")
	}
}

// TestRequest_ForbiddenBytes_ReturnsError checks NUL and newline rejection.
func TestRequest_ForbiddenBytes_ReturnsError(t *testing.T) {
	for _, val := range [][]byte{
		[]byte("a\x00b"),
		[]byte("a\nb"),
		[]byte("a\rb"),
	} {
		v := val
		ctx := WithHandler(context.Background(), func(
			context.Context, Prompt,
		) (Response, error) {
			return Response{Value: v}, nil
		})
		if _, err := Request(ctx, Prompt{}); err == nil {
			t.Errorf("want error for %q", v)
		}
	}
}

// TestRequest_Timeout_ReturnsDeadline checks the context deadline wins.
func TestRequest_Timeout_ReturnsDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(
		context.Background(), 20*time.Millisecond,
	)
	defer cancel()
	ctx = WithHandler(ctx, func(
		ctx context.Context, _ Prompt,
	) (Response, error) {
		<-ctx.Done()

		return Response{}, ctx.Err()
	})

	_, err := Request(ctx, Prompt{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
}

// TestRequest_Cancel_ReturnsCanceled checks cancellation propagates.
func TestRequest_Cancel_ReturnsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ctx = WithHandler(ctx, func(
		ctx context.Context, _ Prompt,
	) (Response, error) {
		<-ctx.Done()

		return Response{}, ctx.Err()
	})
	cancel()

	_, err := Request(ctx, Prompt{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
}

// TestRequest_ZeroesHandlerValue checks the source buffer is cleared.
func TestRequest_ZeroesHandlerValue(t *testing.T) {
	buf := []byte("hunter2")
	ctx := WithHandler(context.Background(), func(
		context.Context, Prompt,
	) (Response, error) {
		return Response{Value: buf}, nil
	})

	val, err := Request(ctx, Prompt{})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	for i, b := range buf {
		if b != 0 {
			t.Fatalf("source byte %d = %d, want 0", i, b)
		}
	}
	if string(val) != "hunter2" {
		t.Errorf("returned value = %q", val)
	}
}

// TestRequest_Concurrent checks concurrent requests are isolated.
func TestRequest_Concurrent(t *testing.T) {
	ctx := WithHandler(context.Background(), func(
		_ context.Context, p Prompt,
	) (Response, error) {
		return Response{Value: []byte(p.ID)}, nil
	})

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id := string(rune('a' + n))
			val, err := Request(ctx, Prompt{ID: id})
			if err != nil {
				t.Errorf("Request: %v", err)

				return
			}
			if string(val) != id {
				t.Errorf("want %q, got %q", id, val)
			}
		}(i)
	}
	wg.Wait()
}

// TestZero_Clears checks Zero overwrites all bytes.
func TestZero_Clears(t *testing.T) {
	b := []byte("secret")
	Zero(b)
	for i, c := range b {
		if c != 0 {
			t.Fatalf("byte %d = %d, want 0", i, c)
		}
	}
}

// TestClassifySudoFailure checks classification precedence.
func TestClassifySudoFailure(t *testing.T) {
	cases := []struct {
		name string
		out  string
		err  error
		want FailureKind
	}{
		{"success", "", nil, FailureNone},
		{"needs password", "sudo: a password is required",
			errors.New("exit 1"), FailureNeedsPassword},
		{"no askpass", "no askpass program specified",
			errors.New("exit 1"), FailureNeedsPassword},
		{"terminal", "a terminal is required", errors.New("exit 1"),
			FailureNeedsPassword},
		{"auth failed", "Sorry, try again.", errors.New("exit 1"),
			FailureAuthFailed},
		{"incorrect", "incorrect password", errors.New("exit 1"),
			FailureAuthFailed},
		{"denied", "user is not in the sudoers file",
			errors.New("exit 1"), FailureDenied},
		{"denied wins", "not in the sudoers file; a password is " +
			"required", errors.New("exit 1"), FailureDenied},
		{"other", "command not found", errors.New("exit 1"),
			FailureOther},
		{"case insensitive", "SUDO: A PASSWORD IS REQUIRED",
			errors.New("exit 1"), FailureNeedsPassword},
	}

	for _, tc := range cases {
		got := ClassifySudoFailure([]byte(tc.out), tc.err)
		if got != tc.want {
			t.Errorf("%s: want %v, got %v", tc.name, tc.want, got)
		}
	}
}
