package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// At start, each running move whose source is gone from the set is logged once, naming the source and no address, and
// is not resumed; a running move on a source still configured is resumed.
func TestAtStartEachMoveWhoseSourceIsGoneIsLoggedOnceByName(t *testing.T) {
	h := setup(t, 0)
	h.holdTwoVCenters(t)
	for id, ref := range map[string]store.SourceRef{
		"r1": {Name: "rome-vc", Kind: "vcenter", Address: "https://vc-rome.example.com"},
		"r2": {Name: "oslo-vc", Kind: "vcenter", Address: "https://vc-oslo.example.com"},
	} {
		ref := ref
		rec := store.Record{ID: id, Plan: testPlan("app-"+id, "vm-"+id, "", 1), Outcome: store.Outcome{Status: store.StatusRunning}, Source: &ref}
		if err := h.st.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	att := h.r.ResumeAll()
	if len(att) != 2 {
		t.Fatalf("attention %+v", att)
	}
	h.mu.Lock()
	logs := append([]string(nil), h.logs...)
	h.mu.Unlock()
	for _, name := range []string{"rome-vc", "oslo-vc"} {
		n := 0
		for _, l := range logs {
			if strings.Contains(l, name) {
				n++
				if strings.Contains(l, "vc-rome.example.com") || strings.Contains(l, "vc-oslo.example.com") {
					t.Errorf("the line shows the source's address: %s", l)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s is named in %d lines, want 1: %q", name, n, logs)
		}
	}
	for _, a := range att {
		if a.Message.Code != "resume-at-start-refused" {
			t.Errorf("attention %+v", a)
		}
		if h.r.Running(a.ID) {
			t.Errorf("move %s was resumed", a.ID)
		}
	}
}

// A move on one vCenter runs and is cancelled while another vCenter takes connections and never answers: a start on the
// other vCenter waits only for the login's limit and names its source, and holds nothing the first move needs.
func TestAMoveOnOneSourceRunsAndCancelsWhileAnotherNeverAnswers(t *testing.T) {
	h := setup(t, 0)
	h.holdTwoVCenters(t)
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	entered := make(chan struct{}, 1)
	london := "https://vc-london.example.com/sdk"
	h.r.cfg.Moves.VCenterLoginTimeout = time.Second
	h.r.cfg.Moves.NewSource = func(ctx context.Context, cfg nfc.VCenterConfig) (moves.VMSource, error) {
		if cfg.URL == london {
			entered <- struct{}{}
			select {
			case <-never:
			case <-ctx.Done():
			}
			return nil, ctx.Err()
		}
		return fakeSource{}, nil
	}
	stuck := make(chan error, 1)
	go func() {
		p := testPlan("web01", "vm-7", "", 1)
		p.VM.VCenter = london
		_, err := h.r.Start(plan.ModeCold, p, "")
		stuck <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the London start never reached its vCenter")
	}

	p := testPlan("app01", "vm-12", "", 1)
	p.VM.VCenter = "https://vc-paris.example.com/sdk"
	if _, err := h.r.Start(plan.ModeCold, p, ""); err != nil {
		t.Fatal(err)
	}
	expectStarted(t, h.fm, "m1")
	done := make(chan error, 1)
	go func() { _, err := h.r.Cancel(context.Background(), "m1"); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancel waited on the other source")
	}
	if rec := waitStatus(t, h.st, "m1", store.StatusFailed); rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	select {
	case err := <-stuck:
		if help.CodeOf(err) != "source-unreachable" || !strings.Contains(err.Error(), "london-vc") {
			t.Fatalf("the London start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the London start waited past the login limit")
	}
}
