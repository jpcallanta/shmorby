package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"
	"shmorby/internal/secret"
)

type replSecretRequest struct {
	ctx      context.Context
	prompt   secret.Prompt
	response chan secret.Response
}

// Returns the REPL credential prompt handler. Piped input fails
// closed instead of reading the shared script stdin.
func (r *REPL) secretHandler() secret.Handler {
	if r == nil {
		return nil
	}

	return func(
		ctx context.Context, p secret.Prompt,
	) (secret.Response, error) {
		if !r.inRaw && !r.stdinTTY {
			return secret.Response{}, errors.New(
				"sudo: password required but no interactive " +
					"prompt available; use " +
					"tools.sudo.auth: file or askpass",
			)
		}

		req := replSecretRequest{
			ctx:      ctx,
			prompt:   p,
			response: make(chan secret.Response),
		}
		select {
		case r.secretRequests() <- req:
		case <-ctx.Done():
			return secret.Response{}, ctx.Err()
		}

		select {
		case resp := <-req.response:
			return resp, nil
		case <-ctx.Done():
			return secret.Response{}, ctx.Err()
		}
	}
}

// Returns the channel used to deliver credential prompts to the REPL
// event loop.
func (r *REPL) secretRequests() chan replSecretRequest {
	r.secretReqOnce.Do(func() {
		r.secretReqChan = make(chan replSecretRequest)
	})

	return r.secretReqChan
}

// Reads one credential request on the REPL event loop.
func (r *REPL) handleSecretRequest(req replSecretRequest) {
	r.suspendSpinners()
	defer r.resumeSpinners()
	val, err := r.readPassword(req.ctx, req.prompt.Prompt)

	resp := secret.Response{Value: val}
	if err != nil {
		secret.Zero(val)
		resp.Value = nil
		resp.Err = err
		if errors.Is(err, secret.ErrCanceled) {
			resp.Err = secret.ErrCanceled
		}
	}

	select {
	case req.response <- resp:
	case <-req.ctx.Done():
		secret.Zero(resp.Value)
	}
}

// Reads a masked password with terminal echo disabled. A canonical
// TTY is temporarily switched to raw mode so reads honor ctx and Esc.
func (r *REPL) readPassword(
	ctx context.Context, prompt string,
) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !r.inRaw && !r.stdinTTY {
		return nil, errors.New(
			"password prompt unavailable in non-interactive mode",
		)
	}

	r.prepareInputPrompt()
	fmt.Fprint(r.Out, prompt)
	if !r.inRaw {
		oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			fmt.Fprint(r.Out, "\r\n")

			return nil, fmt.Errorf(
				"enable masked password input: %w", err,
			)
		}
		defer term.Restore(int(os.Stdin.Fd()), oldState)
	}

	return readMaskedLineWithAbort(
		ctx, r.readInputByte, r.Out, r.discardSecretLine,
	)
}

// Reads one masked line using next. Esc and Ctrl-C cancel. Partial
// input is discarded on cancellation and not reused as REPL input.
func readMaskedLineWithAbort(
	ctx context.Context,
	next func(context.Context) (byte, error),
	out io.Writer,
	onAbort func(),
) ([]byte, error) {
	var line []byte

	abort := func(err error) ([]byte, error) {
		if onAbort != nil {
			onAbort()
		}
		secret.Zero(line)
		fmt.Fprint(out, "\r\n")

		return nil, err
	}

	for {
		c, err := next(ctx)
		if err != nil {
			return abort(err)
		}

		switch c {
		case '\r', '\n':
			fmt.Fprint(out, "\r\n")

			return line, nil
		case 3, 26, 27:
			return abort(secret.ErrCanceled)
		case 8, 127:
			if len(line) > 0 {
				line = line[:len(line)-1]
				fmt.Fprint(out, "\b \b")
			}
		default:
			if c < 32 || len(line) >= secret.MaxValueBytes {
				continue
			}
			line = append(line, c)
			fmt.Fprint(out, "*")
		}
	}
}
