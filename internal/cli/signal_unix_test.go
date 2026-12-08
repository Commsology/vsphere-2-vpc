//go:build !windows

package cli

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
)

func TestSIGTERMEndsTheProcessWithoutCancellingAWarmMove(t *testing.T) {
	for _, tc := range []struct {
		sig  syscall.Signal
		term bool
	}{{syscall.SIGTERM, true}, {syscall.SIGINT, false}} {
		ctx, stop := SignalContext(context.Background())
		if err := syscall.Kill(syscall.Getpid(), tc.sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("%v did not end the context", tc.sig)
		}
		if got := errors.Is(context.Cause(ctx), engine.ErrTerminated); got != tc.term {
			t.Errorf("%v: cause %v", tc.sig, context.Cause(ctx))
		}
		stop()
	}
}
