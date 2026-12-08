package moves

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/source"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// coldEngine ends a cold record through Resume, as the engine does with a cancel request in place. A plain tidy-up
// would leave a kept server running (#127), so a Tidy call fails the test.
type coldEngine struct {
	Mover
	t        *testing.T
	locked   *bool
	resumed  *bool
	outcome  store.Outcome
	resumeOK error
}

func (m coldEngine) Resume(_ context.Context, id string, _ engine.Options) (store.Record, error) {
	if !*m.locked {
		m.t.Error("the record was ended without the move's lock")
	}
	*m.resumed = true
	return store.Record{ID: id, Outcome: m.outcome}, m.resumeOK
}

func (m coldEngine) Tidy(context.Context, string) error {
	m.t.Error("a cold record was tidied, which leaves a kept server running, instead of ended by Resume")
	return nil
}

// A cold vSphere move whose process has gone is ended by the engine's Resume with the cancel request in place, under
// the move's lock, so a server it kept is removed before its confirm step passes and kept after it (#127, D54).
func TestCancelFromRecordEndsAColdMoveThroughResumeUnderTheLock(t *testing.T) {
	p := plan.Plan{Version: 1, Mode: plan.ModeCold, Target: plan.Target{Region: "eu-de"}}
	kept := store.Ledger{Entries: []store.Entry{{Type: "instance", Name: "app01-moved", ID: "inst-1", State: store.EntryKept}}}
	for _, tc := range []struct {
		name     string
		outcome  store.Outcome
		engineEr error
		wantErr  string
	}{
		// the engine ends a cancelled cold move with the cancel as its error
		{"cancelled before confirm", store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}, context.Canceled, ""},
		{"finished after confirm", store.Outcome{Status: store.StatusSucceeded, TargetInstanceID: "inst-1"}, nil, ""},
		{"still running", store.Outcome{Status: store.StatusRunning}, nil, "move-cancel-failed"},
		{"the tidy-up failed", store.Outcome{Status: store.StatusFailed, ErrorCode: "tidy-failed"}, errors.New("tidy failed"), "move-cancel-failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			saveRecord(t, h.dir, store.Record{ID: "c1", Plan: p, Ledger: kept, Outcome: store.Outcome{Status: store.StatusRunning, TargetInstanceID: "inst-1"}})
			d := h.deps()
			var locked, resumed bool
			d.Locks.Lock = func(string, int) (func(), error) { locked = true; return func() { locked = false }, nil }
			d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover {
				return coldEngine{t: t, locked: &locked, resumed: &resumed, outcome: tc.outcome, resumeOK: tc.engineEr}
			}
			rec, err := d.CancelFromRecord(context.Background(), "c1", func(string) {})
			if !resumed || help.CodeOf(err) != tc.wantErr {
				t.Fatalf("resumed %v err %v", resumed, err)
			}
			if rec.Outcome.Status != tc.outcome.Status {
				t.Fatalf("record %+v", rec.Outcome)
			}
		})
	}
	t.Run("a live process holds the lock", func(t *testing.T) {
		h := newHarness(t)
		saveRecord(t, h.dir, store.Record{ID: "c1", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
		d := h.deps()
		d.Locks.Lock = func(string, int) (func(), error) { return nil, errors.New("held") }
		d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover {
			return coldEngine{t: t, locked: new(bool), resumed: new(bool)}
		}
		if _, err := d.CancelFromRecord(context.Background(), "c1", func(string) {}); help.CodeOf(err) != "move-already-running" {
			t.Fatalf("err = %v", err)
		}
	})
}

// A cancel of a cold move whose process has gone builds the engine with a vCenter source when vCenter is configured, so
// the engine's tidy-up removes the tool's snapshot from the source VM (#131). When vCenter is not configured or cannot
// be reached, the engine is built with no source, the move still ends, and the operator is told in the log.
func TestCancelFromRecordOfAColdMoveBuildsTheEngineWithVCenter(t *testing.T) {
	p := plan.Plan{Version: 1, Mode: plan.ModeCold, Target: plan.Target{Region: "eu-de"}}
	rec := store.Record{ID: "c1", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}}
	for _, tc := range []struct {
		name     string
		env      func(string) string
		loginErr error
		wantSrc  bool
		wantLog  string
	}{
		{"vCenter configured", nil, nil, true, ""},
		{"vCenter not configured", func(k string) string {
			if strings.HasPrefix(k, "GOVC_") {
				return ""
			}
			return testEnv[k]
		}, nil, false, "not configured"},
		{"vCenter unreachable", nil, fmt.Errorf("login as admin with password %s failed", secretPW), false, "could not be reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			saveRecord(t, h.dir, rec)
			d := h.deps()
			if tc.env != nil {
				d.Getenv = tc.env
			}
			logins := 0
			d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
				logins++
				if tc.loginErr != nil {
					return nil, tc.loginErr
				}
				return &fakeSource{}, nil
			}
			var got source.Source
			var locked, resumed bool
			d.Locks.Lock = func(string, int) (func(), error) { locked = true; return func() { locked = false }, nil }
			d.NewEngine = func(src source.Source, _ vpc.Client, _ *store.FileStore) Mover {
				got = src
				return coldEngine{t: t, locked: &locked, resumed: &resumed,
					outcome: store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}, resumeOK: context.Canceled}
			}
			var logged []string
			out, err := d.CancelFromRecord(context.Background(), "c1", func(m string) { logged = append(logged, m) })
			if err != nil || !resumed || out.Outcome.ErrorCode != "move-cancelled" {
				t.Fatalf("resumed %v err %v outcome %+v", resumed, err, out.Outcome)
			}
			if (got != nil) != tc.wantSrc {
				t.Fatalf("engine source %v, want one: %v", got, tc.wantSrc)
			}
			if tc.env != nil && logins != 0 {
				t.Errorf("logged in to vCenter %d times with no settings", logins)
			}
			joined := strings.Join(logged, "\n")
			if tc.wantLog != "" && !strings.Contains(joined, tc.wantLog) {
				t.Errorf("log %q does not say %q", joined, tc.wantLog)
			}
			if tc.loginErr != nil && !strings.Contains(joined, "could not be reached") {
				t.Fatal("the unreachable case logged nothing to check")
			}
			if strings.Contains(joined, secretPW) {
				t.Error("the log holds the vCenter password")
			}
		})
	}
}

// A vCenter that never answers the login does not hold the cancel: the login is stopped at the limit, the engine is
// built with no source and the move ends.
func TestCancelFromRecordStopsAHungVCenterLogin(t *testing.T) {
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "c1", Plan: plan.Plan{Version: 1, Mode: plan.ModeCold, Target: plan.Target{Region: "eu-de"}},
		Outcome: store.Outcome{Status: store.StatusRunning}})
	d := h.deps()
	d.VCenterLoginTimeout = 10 * time.Millisecond
	d.NewSource = func(ctx context.Context, _ nfc.VCenterConfig) (VMSource, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	var got source.Source = &fakeSource{}
	var locked, resumed bool
	d.Locks.Lock = func(string, int) (func(), error) { locked = true; return func() { locked = false }, nil }
	d.NewEngine = func(src source.Source, _ vpc.Client, _ *store.FileStore) Mover {
		got = src
		return coldEngine{t: t, locked: &locked, resumed: &resumed,
			outcome: store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}, resumeOK: context.Canceled}
	}
	done := make(chan error, 1)
	go func() { _, err := d.CancelFromRecord(context.Background(), "c1", func(string) {}); done <- err }()
	select {
	case err := <-done:
		if err != nil || !resumed || got != nil {
			t.Fatalf("err %v resumed %v source %v", err, resumed, got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancel is held by a vCenter login that never answers")
	}
}

// sessionSource is a vCenter source that counts its logouts and says whether the engine had finished with it.
type sessionSource struct {
	fakeSource
	logouts      *int
	engineDone   *bool
	logoutBefore *bool
}

func (s sessionSource) Logout(context.Context) error {
	*s.logouts++
	if !*s.engineDone {
		*s.logoutBefore = true
	}
	return nil
}

// A cancel that logs in to vCenter logs out again once the engine has ended the move, so repeated cancels leave no
// idle vCenter sessions (#134). A cancel that did not log in has nothing to log out of.
func TestCancelFromRecordLogsOutOfVCenterAfterTheEngineIsDone(t *testing.T) {
	p := plan.Plan{Version: 1, Mode: plan.ModeCold, Target: plan.Target{Region: "eu-de"}}
	h := newHarness(t)
	saveRecord(t, h.dir, store.Record{ID: "c1", Plan: p, Outcome: store.Outcome{Status: store.StatusRunning}})
	d := h.deps()
	var logouts int
	var engineDone, logoutBefore bool
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		return &sessionSource{logouts: &logouts, engineDone: &engineDone, logoutBefore: &logoutBefore}, nil
	}
	var locked, resumed bool
	d.Locks.Lock = func(string, int) (func(), error) { locked = true; return func() { locked = false }, nil }
	d.NewEngine = func(source.Source, vpc.Client, *store.FileStore) Mover {
		return doneEngine{coldEngine{t: t, locked: &locked, resumed: &resumed,
			outcome: store.Outcome{Status: store.StatusFailed, ErrorCode: "move-cancelled"}, resumeOK: context.Canceled}, &engineDone}
	}
	if _, err := d.CancelFromRecord(context.Background(), "c1", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if logouts != 1 {
		t.Fatalf("logged out %d times, want 1", logouts)
	}
	if logoutBefore {
		t.Error("the session was ended before the engine had finished with it")
	}
}

// doneEngine marks when the engine's Resume has returned.
type doneEngine struct {
	coldEngine
	done *bool
}

func (m doneEngine) Resume(ctx context.Context, id string, o engine.Options) (store.Record, error) {
	rec, err := m.coldEngine.Resume(ctx, id, o)
	*m.done = true
	return rec, err
}

// Proposing a vSphere plan logs out of vCenter once the VM is read (#134).
func TestProposeLogsOutOfVCenter(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	var logouts int
	var engineDone, logoutBefore bool
	d.NewSource = func(context.Context, nfc.VCenterConfig) (VMSource, error) {
		return &sessionSource{logouts: &logouts, engineDone: &engineDone, logoutBefore: &logoutBefore}, nil
	}
	if _, _, err := d.Propose(context.Background(), proposeRequest()); err != nil {
		t.Fatal(err)
	}
	if logouts != 1 {
		t.Fatalf("logged out %d times, want 1", logouts)
	}
}
