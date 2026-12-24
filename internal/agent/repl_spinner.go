package agent

import (
	"fmt"
	"time"
)

// Starts the thinking spinner and records its stop channels.
func (r *REPL) startThinkingSpinner() {
	r.stopThinkingSpinner()

	r.spinnerMu.Lock()
	if r.spinnerPaused {
		r.spinnerMu.Unlock()

		return
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	r.thinkingDone = done
	r.thinkingSpinnerDone = finished

	go func() {
		defer close(finished)
		ticker := time.NewTicker(100 * time.Millisecond)
		start := time.Now()
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				fmt.Fprint(
					r.Out, ThinkingLine(time.Since(start)),
				)
			case <-done:
				fmt.Fprint(r.Out, ClearLine())

				return
			}
		}
	}()
	r.spinnerMu.Unlock()
}

// Starts the tool spinner and records its stop channels.
func (r *REPL) startToolSpinner() {
	r.stopToolSpinner()

	r.spinnerMu.Lock()
	if r.spinnerPaused {
		r.spinnerToolPending = true
		r.spinnerMu.Unlock()

		return
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	r.toolDone = done
	r.toolSpinnerDone = finished

	go func() {
		defer close(finished)
		ticker := time.NewTicker(100 * time.Millisecond)
		start := time.Now()
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				fmt.Fprint(
					r.Out, RunningLine(time.Since(start)),
				)
			case <-done:
				fmt.Fprint(r.Out, ClearLine())

				return
			}
		}
	}()
	r.spinnerMu.Unlock()
}

// Stops and drains the thinking spinner.
func (r *REPL) stopThinkingSpinner() {
	r.spinnerMu.Lock()
	done := r.thinkingDone
	finished := r.thinkingSpinnerDone
	r.thinkingDone = nil
	r.thinkingSpinnerDone = nil
	if done != nil {
		close(done)
	}
	r.spinnerMu.Unlock()

	if finished != nil {
		<-finished
	}
}

// Stops and drains the tool spinner.
func (r *REPL) stopToolSpinner() {
	r.spinnerMu.Lock()
	done := r.toolDone
	finished := r.toolSpinnerDone
	r.toolDone = nil
	r.toolSpinnerDone = nil
	if r.spinnerPaused && done != nil {
		r.spinnerToolPending = true
	}
	if done != nil {
		close(done)
	}
	r.spinnerMu.Unlock()

	if finished != nil {
		<-finished
	}
}

// Stops spinner output while a prompt is active.
func (r *REPL) suspendSpinners() {
	r.spinnerMu.Lock()
	r.spinnerPaused = true
	r.spinnerMu.Unlock()
	r.stopSpinners()
}

// Resumes spinner output after a prompt is dismissed.
func (r *REPL) resumeSpinners() {
	r.spinnerMu.Lock()
	r.spinnerPaused = false
	pending := r.spinnerToolPending
	r.spinnerToolPending = false
	r.spinnerMu.Unlock()

	if pending {
		r.startToolSpinner()
	}
}

// Stops and drains both spinner goroutines.
func (r *REPL) stopSpinners() {
	r.stopThinkingSpinner()
	r.stopToolSpinner()
}
