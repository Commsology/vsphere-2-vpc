package guestcutover

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunHookReturnsNilWhenTheProgramExitsZero(t *testing.T) {
	if err := RunHook(context.Background(), script(t, "exit 0")); err != nil {
		t.Fatal(err)
	}
}

func TestRunHookReturnsTheExitStatusAndWhatTheProgramSaid(t *testing.T) {
	err := RunHook(context.Background(), script(t, "echo database is busy >&2; exit 3"))
	if err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "database is busy") {
		t.Fatalf("err %v", err)
	}
}

func TestRunHookKillsAProgramThatOutlastsItsTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := RunHook(ctx, script(t, "exec sleep 30"))
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
}

func TestRunHookRefusesAProgramThatIsNotAnAbsolutePath(t *testing.T) {
	if err := RunHook(context.Background(), "stop-db"); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("err %v", err)
	}
}
