package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// A move the command line runs ends its vCenter session when it ends (#167).
func TestLocalMoveStartLogsOutOfVCenter(t *testing.T) {
	h := newHarness(t)
	pf := h.planFile()
	h.srcCalls, h.src.logouts = 0, 0
	if code, out := h.run("move", "start", "--cold", pf); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if h.srcCalls != 1 || h.src.logouts != 1 {
		t.Fatalf("%d logins, %d logouts; want 1 of each", h.srcCalls, h.src.logouts)
	}
}

// A resume the command line runs ends its vCenter session, also when another process holds the move (#167).
func TestLocalMoveResumeLogsOutOfVCenter(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "r1", Warm: &store.Warm{}, Plan: plan.Plan{Target: plan.Target{Region: "eu-de"}}, Outcome: store.Outcome{Status: store.StatusRunning}})
	if code, out := h.run("move", "resume", "r1"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if h.srcCalls != 1 || h.src.logouts != 1 {
		t.Fatalf("%d logins, %d logouts; want 1 of each", h.srcCalls, h.src.logouts)
	}
	// another process holds the move once vCenter is logged in to
	_ = os.WriteFile(filepath.Join(h.dir, "moves", "r1", "pid"), []byte("777\n"), 0o600)
	h.newLock = func(string, int) (func(), error) { return nil, os.ErrExist }
	if code, _ := h.run("move", "resume", "r1"); code == 0 {
		t.Fatal("the resume ran while another process held the move")
	}
	if h.srcCalls != 2 || h.src.logouts != 2 {
		t.Fatalf("refused resume: %d logins, %d logouts; want 2 of each", h.srcCalls, h.src.logouts)
	}
}
