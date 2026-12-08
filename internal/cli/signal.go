package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
)

// SignalContext is the context a command runs under. SIGINT (Ctrl-C, and what move cancel sends) cancels it: a move
// then stops and removes what it made. SIGTERM (systemctl stop, a reboot, a plain kill) cancels it with the cause
// engine.ErrTerminated: a warm move that is copying then leaves its record running for move resume, unless it has a
// cancel request. A cold move treats both as a cancel. stop releases the signals.
func SignalContext(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case s := <-ch:
			if s == syscall.SIGTERM {
				cancel(engine.ErrTerminated)
				return
			}
			cancel(nil)
		case <-done:
		}
	}()
	return ctx, func() {
		signal.Stop(ch)
		close(done)
		cancel(nil)
	}
}
