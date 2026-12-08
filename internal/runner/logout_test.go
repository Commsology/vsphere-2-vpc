package runner

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// sessions counts the vCenter sessions the moves of a runner open and end.
type sessions struct {
	mu      sync.Mutex
	opened  int
	logouts int
}

func (s *sessions) counts() (opened, logouts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opened, s.logouts
}

// loggedSource is a vCenter source that counts its logouts.
type loggedSource struct {
	fakeSource
	s *sessions
}

func (l loggedSource) Logout(context.Context) error {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	l.s.logouts++
	return nil
}

func countSessions(h *harness) *sessions {
	s := &sessions{}
	h.r.cfg.Moves.NewSource = func(context.Context, nfc.VCenterConfig) (moves.VMSource, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.opened++
		return loggedSource{s: s}, nil
	}
	return s
}

func waitLogouts(t *testing.T, s *sessions, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		opened, logouts := s.counts()
		if logouts == want && opened == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d sessions opened, %d ended; want %d of each", opened, logouts, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// A move v2vd runs ends its vCenter session when it ends, and not while it runs (#167).
func TestMoveLogsOutOfVCenterWhenItEnds(t *testing.T) {
	for _, c := range []struct {
		name   string
		end    func(h *harness)
		status string
	}{
		{"success", func(h *harness) { h.fm.release("m1") }, store.StatusSucceeded},
		{"cancel", func(h *harness) {
			if _, err := h.r.Cancel(context.Background(), "m1"); err != nil {
				t.Fatal(err)
			}
		}, store.StatusFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := setup(t, 0)
			s := countSessions(h)
			if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-1", "", 1), ""); err != nil {
				t.Fatal(err)
			}
			expectStarted(t, h.fm, "m1")
			if _, logouts := s.counts(); logouts != 0 {
				t.Fatal("the session was ended while the move ran")
			}
			c.end(h)
			waitStatus(t, h.st, "m1", c.status)
			waitLogouts(t, s, 1)
		})
	}
}

// A start that is refused after vCenter was logged in to ends that session (#167).
func TestRefusedStartLogsOutOfVCenter(t *testing.T) {
	h := setup(t, 0)
	if err := h.st.SaveRecord(store.Record{ID: "local", Plan: testPlan("app01", "vm-1", "", 1), Outcome: store.Outcome{Status: store.StatusRunning}}); err != nil {
		t.Fatal(err)
	}
	s := countSessions(h)
	if _, err := h.r.Start(plan.ModeCold, testPlan("app01", "vm-2", "", 1), ""); help.CodeOf(err) != "move-target-in-use" {
		t.Fatalf("code %q (%v)", help.CodeOf(err), err)
	}
	waitLogouts(t, s, 1)
}

// A move v2vd resumes ends its vCenter session when it ends (#167).
func TestResumedMoveLogsOutOfVCenterWhenItEnds(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "a", testPlan("a", "vm-1", "", 1))
	s := countSessions(h)
	if att := h.r.ResumeAll(); len(att) != 0 {
		t.Fatalf("attention = %+v", att)
	}
	expectStarted(t, h.fm, "a")
	h.fm.release("a")
	waitStatus(t, h.st, "a", store.StatusSucceeded)
	waitLogouts(t, s, 1)
}

// A move that fails ends its vCenter session too (#167).
func TestFailedMoveLogsOutOfVCenter(t *testing.T) {
	h := setup(t, 0)
	runningRecord(t, h.st, "a", testPlan("a", "vm-1", "", 1))
	h.fm.mu.Lock()
	h.fm.resumeErr["a"] = errors.New("the copy failed")
	h.fm.mu.Unlock()
	s := countSessions(h)
	h.r.ResumeAll()
	waitEnded(t, h.r, "a")
	waitLogouts(t, s, 1)
}
