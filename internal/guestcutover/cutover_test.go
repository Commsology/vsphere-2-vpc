package guestcutover

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// rig records every call in order so a test can read the sequence the source saw.
type rig struct {
	mu    sync.Mutex
	calls []string

	mounts   []Mount
	skipped  []Skipped
	fenceErr error
	hookErr  error
	freezeAt string // a mount path whose freeze fails
	thawErr  error
	powerErr error
	finalErr error
	// onFinal runs inside the final pass, before it returns
	onFinal func()
	// finalLog is what the final pass itself says in its report
	finalLog []string

	timers []*fakeTimer
}

func (r *rig) log(s string) {
	r.mu.Lock()
	r.calls = append(r.calls, s)
	r.mu.Unlock()
}

func (r *rig) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped bool
	fired   bool
}

func (t *fakeTimer) Stop() bool {
	was := !t.stopped && !t.fired
	t.stopped = true
	return was
}

func (t *fakeTimer) fire() {
	if t.stopped || t.fired {
		return
	}
	t.fired = true
	t.f()
}

type rigFence struct{ r *rig }

func (f rigFence) On(allow []string) error {
	f.r.log("fence-on " + strings.Join(allow, ","))
	return f.r.fenceErr
}
func (f rigFence) Off() error { f.r.log("fence-off"); return nil }

type rigFreezer struct{ r *rig }

func (f rigFreezer) Mounts() ([]Mount, []Skipped, error) { return f.r.mounts, f.r.skipped, nil }
func (f rigFreezer) Freeze(m Mount) error {
	f.r.log("freeze " + m.Path)
	if m.Path == f.r.freezeAt {
		return errors.New("EOPNOTSUPP")
	}
	return nil
}
func (f rigFreezer) Thaw(m Mount) error { f.r.log("thaw " + m.Path); return f.r.thawErr }

type rigPower struct{ r *rig }

func (p rigPower) PowerOff() error { p.r.log("power-off"); return p.r.powerErr }

type rigFinal struct{ r *rig }

func (f rigFinal) Run(ctx context.Context) (guestlink.Report, error) {
	f.r.log("final-pass")
	if f.r.onFinal != nil {
		f.r.onFinal()
	}
	if f.r.finalErr != nil {
		return guestlink.Report{}, f.r.finalErr
	}
	return guestlink.Report{Pass: 9, Bytes: 1234, Log: f.r.finalLog}, nil
}

func newRig() (*rig, *Cutover) {
	r := &rig{mounts: []Mount{{Path: "/var/lib/db"}, {Path: "/var"}, {Path: "/"}}}
	c := New(Config{
		Fence: rigFence{r}, Freezer: rigFreezer{r}, Power: rigPower{r}, Final: rigFinal{r}, Allow: []string{"10.1.0.4"},
		Hook: func(ctx context.Context, program string) error {
			r.log("hook " + program)
			return r.hookErr
		},
		AfterFunc: func(d time.Duration, f func()) Timer {
			t := &fakeTimer{d: d, f: f}
			r.mu.Lock()
			r.timers = append(r.timers, t)
			r.mu.Unlock()
			return t
		},
	})
	return r, c
}

var full = guestlink.StopSettings{Fence: true, Quiesce: true, Hook: "/usr/local/bin/stop-db", WatchdogSeconds: 300}

func stop(c *Cutover, s guestlink.StopSettings) (guestlink.Report, []guestlink.Report) {
	var sent []guestlink.Report
	rep := c.Stop(context.Background(), s, func(r guestlink.Report) { sent = append(sent, r) })
	return rep, sent
}

func TestStopRunsFenceHookFreezeFinalPassAndPowersOffInThatOrder(t *testing.T) {
	r, c := newRig()
	rep, _ := stop(c, full)
	want := []string{"fence-on 10.1.0.4", "hook /usr/local/bin/stop-db", "freeze /var/lib/db", "freeze /var", "freeze /", "final-pass", "power-off"}
	if got := r.seen(); !slices.Equal(got, want) {
		t.Fatalf("calls:\n got %v\nwant %v", got, want)
	}
	if !rep.Final || rep.Abandoned || rep.Error != "" {
		t.Fatalf("report %+v", rep)
	}
	if rep.Pass != 9 || rep.Bytes != 1234 {
		t.Fatalf("the report should carry the final pass's numbers, got %+v", rep)
	}
}

func TestStopNeverThawsOrUnfencesASourceThatWasConfirmedAndPoweredOff(t *testing.T) {
	r, c := newRig()
	stop(c, full)
	for _, call := range r.seen() {
		if strings.HasPrefix(call, "thaw") || call == "fence-off" {
			t.Fatalf("the source was released after the stop: %v", r.seen())
		}
	}
	if err := c.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestTheConfirmedReportIsSentBeforeThePowerOff(t *testing.T) {
	r, c := newRig()
	var at []string
	c.Stop(context.Background(), full, func(rep guestlink.Report) {
		if rep.Final {
			at = r.seen()
		}
	})
	if len(at) == 0 || at[len(at)-1] != "final-pass" {
		t.Fatalf("the report must go out after the final pass and before power-off; calls at that moment: %v", at)
	}
}

func TestTheWatchdogIsArmedForThePlansLimitBeforeAnythingIsChanged(t *testing.T) {
	r, c := newRig()
	r.onFinal = func() {
		if len(r.timers) != 1 || r.timers[0].d != 300*time.Second {
			t.Fatalf("timers %+v", r.timers)
		}
	}
	stop(c, full)
	if !r.timers[0].stopped {
		t.Fatal("the watchdog must be stopped when the worker confirms")
	}
}

func TestTheWatchdogThawsBeforeItUnfencesAndTheStopIsAbandoned(t *testing.T) {
	r, c := newRig()
	r.onFinal = func() { r.timers[0].fire() }
	rep, sent := stop(c, full)
	got := r.seen()
	want := []string{"fence-on 10.1.0.4", "hook /usr/local/bin/stop-db", "freeze /var/lib/db", "freeze /var", "freeze /", "final-pass",
		"thaw /", "thaw /var", "thaw /var/lib/db", "fence-off"}
	if !slices.Equal(got, want) {
		t.Fatalf("calls:\n got %v\nwant %v", got, want)
	}
	if !rep.Abandoned || rep.Final {
		t.Fatalf("report %+v", rep)
	}
	if len(sent) == 0 || !sent[len(sent)-1].Abandoned {
		t.Fatalf("the worker was not told: %+v", sent)
	}
}

func TestAConfirmationThatLosesTheRaceToTheWatchdogIsNotPoweredOff(t *testing.T) {
	r, c := newRig()
	// the final pass returns success after the watchdog has already thawed
	r.onFinal = func() { r.timers[0].fire() }
	rep, _ := stop(c, full)
	if slices.Contains(r.seen(), "power-off") || rep.Final {
		t.Fatalf("a thawed source must not be powered off: %v %+v", r.seen(), rep)
	}
	if !rep.Abandoned || rep.Error != guestlink.WatchdogReason {
		t.Fatalf("the stop that lost the race must say the watchdog ended it: %+v", rep)
	}
}

func TestAWatchdogThatFiresAfterTheConfirmationDoesNothing(t *testing.T) {
	r, c := newRig()
	r.powerErr = nil
	stop(c, full)
	r.timers[0].fire()
	for _, call := range r.seen() {
		if strings.HasPrefix(call, "thaw") || call == "fence-off" {
			t.Fatalf("the watchdog released a confirmed source: %v", r.seen())
		}
	}
}

func TestAFailedFenceLeavesTheSourceUntouchedAndAbandons(t *testing.T) {
	r, c := newRig()
	r.fenceErr = errors.New("nft: not found")
	rep, _ := stop(c, full)
	if !rep.Abandoned || !strings.Contains(rep.Error, "nft: not found") {
		t.Fatalf("report %+v", rep)
	}
	for _, call := range r.seen() {
		if strings.HasPrefix(call, "freeze") || call == "power-off" || call == "final-pass" {
			t.Fatalf("nothing may be frozen or stopped: %v", r.seen())
		}
	}
	if !r.timers[0].stopped {
		t.Fatal("the watchdog must be stopped when the stop is abandoned")
	}
}

func TestAFailedHookStopsBeforeTheFreezeAndUnfences(t *testing.T) {
	r, c := newRig()
	r.hookErr = errors.New("exit status 3")
	rep, _ := stop(c, full)
	want := []string{"fence-on 10.1.0.4", "hook /usr/local/bin/stop-db", "fence-off"}
	if !slices.Equal(r.seen(), want) || !rep.Abandoned || !strings.Contains(rep.Error, "exit status 3") {
		t.Fatalf("calls %v report %+v", r.seen(), rep)
	}
}

// The filesystem whose freeze failed is thawed too, because a freeze that fails half way (a timeout) can leave it frozen.
func TestAFreezeThatFailsThawsWhatWasFrozenInReverseAndUnfences(t *testing.T) {
	r, c := newRig()
	r.freezeAt = "/"
	rep, _ := stop(c, full)
	want := []string{"fence-on 10.1.0.4", "hook /usr/local/bin/stop-db", "freeze /var/lib/db", "freeze /var", "freeze /",
		"thaw /", "thaw /var", "thaw /var/lib/db", "fence-off"}
	if !slices.Equal(r.seen(), want) || !rep.Abandoned {
		t.Fatalf("calls %v report %+v", r.seen(), rep)
	}
}

func TestAFinalPassThatFailsReleasesTheSourceAndAbandons(t *testing.T) {
	r, c := newRig()
	r.finalErr = errors.New("the worker did not confirm")
	rep, _ := stop(c, full)
	got := r.seen()
	if slices.Contains(got, "power-off") || !rep.Abandoned || got[len(got)-1] != "fence-off" || !slices.Contains(got, "thaw /") {
		t.Fatalf("calls %v report %+v", got, rep)
	}
	if !strings.Contains(rep.Error, "the worker did not confirm") {
		t.Fatalf("report %+v", rep)
	}
}

func TestAPowerOffThatFailsLeavesTheSourceFrozenAndSaysSo(t *testing.T) {
	r, c := newRig()
	r.powerErr = errors.New("EPERM")
	rep, _ := stop(c, full)
	if !rep.Final || rep.Abandoned || !strings.Contains(rep.Error, "EPERM") {
		t.Fatalf("report %+v", rep)
	}
	for _, call := range r.seen() {
		if strings.HasPrefix(call, "thaw") || call == "fence-off" {
			t.Fatalf("the confirmed source must stay frozen: %v", r.seen())
		}
	}
}

func TestStopWithFenceAndQuiesceOffOnlyMakesTheFinalPassAndPowersOff(t *testing.T) {
	r, c := newRig()
	stop(c, guestlink.StopSettings{WatchdogSeconds: 300})
	want := []string{"final-pass", "power-off"}
	if !slices.Equal(r.seen(), want) {
		t.Fatalf("calls %v", r.seen())
	}
}

func TestStopWithQuiesceOffDoesNotRunTheHook(t *testing.T) {
	r, c := newRig()
	stop(c, guestlink.StopSettings{Fence: true, Hook: "/x", WatchdogSeconds: 300})
	if slices.Contains(r.seen(), "hook /x") {
		t.Fatalf("the hook belongs to quiesce: %v", r.seen())
	}
}

func TestStopWithNoHookNamedRunsNoHook(t *testing.T) {
	r, c := newRig()
	stop(c, guestlink.StopSettings{Quiesce: true, WatchdogSeconds: 300})
	for _, call := range r.seen() {
		if strings.HasPrefix(call, "hook") {
			t.Fatalf("calls %v", r.seen())
		}
	}
}

func TestReleaseThawsEveryFilesystemThenUnfences(t *testing.T) {
	r, c := newRig()
	r.onFinal = func() {
		// a second command asks for the release while the final pass is waiting
		if err := c.Release(); err != nil {
			t.Fatal(err)
		}
	}
	r.finalErr = errors.New("ended by the release")
	stop(c, full)
	got := r.seen()
	// the release ran the thaw and unfence once; the failed final pass found nothing more to release
	n := 0
	for _, call := range got {
		if call == "fence-off" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the source was unfenced %d times: %v", n, got)
	}
}

func TestReleaseWhenNothingIsHeldDoesNothing(t *testing.T) {
	r, c := newRig()
	if err := c.Release(); err != nil || len(r.seen()) != 0 {
		t.Fatalf("err %v calls %v", err, r.seen())
	}
}

func TestReleaseKeepsGoingAfterAFilesystemWillNotThawAndReportsIt(t *testing.T) {
	r, c := newRig()
	r.thawErr = errors.New("EINVAL")
	r.finalErr = errors.New("no")
	rep, _ := stop(c, full)
	got := r.seen()
	for _, want := range []string{"thaw /", "thaw /var", "thaw /var/lib/db", "fence-off"} {
		if !slices.Contains(got, want) {
			t.Fatalf("%q missing: %v", want, got)
		}
	}
	if !strings.Contains(strings.Join(rep.Log, "\n"), "EINVAL") {
		t.Fatalf("a thaw that failed must be in the log: %+v", rep.Log)
	}
}

func TestTheLogRecordsWhatWasDoneAndSkipped(t *testing.T) {
	r, c := newRig()
	r.skipped = []Skipped{{Path: "/boot/efi", FSType: "vfat", Reason: "vfat cannot be frozen"}}
	rep, _ := stop(c, full)
	log := strings.Join(rep.Log, "\n")
	for _, want := range []string{"fenced", "hook", "froze /var/lib/db", "froze /", "/boot/efi", "final pass confirmed"} {
		if !strings.Contains(log, want) {
			t.Fatalf("%q missing from log:\n%s", want, log)
		}
	}
}

func TestTheLogOfTheFinalPassIsKeptInTheReportOfTheStop(t *testing.T) {
	r, c := newRig()
	r.finalLog = []string{"disk 0: compared whole"}
	rep, _ := stop(c, full)
	log := strings.Join(rep.Log, "\n")
	if !strings.Contains(log, "disk 0: compared whole") || !strings.Contains(log, "froze /") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestQuietIsOnWhileTheSourceIsHeldAndOffAfterARelease(t *testing.T) {
	r, c := newRig()
	r.onFinal = func() {
		if !Quiet() {
			t.Fatal("the agent must log nothing to stderr while the source is frozen")
		}
	}
	r.finalErr = errors.New("no")
	stop(c, full)
	if Quiet() {
		t.Fatal("quiet must end when the source is released")
	}
}

func TestAHookTimeoutIsNeverMoreThanHalfTheWatchdog(t *testing.T) {
	r, c := newRig()
	var got time.Duration
	c.cfg.Hook = func(ctx context.Context, program string) error {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Fatal("the hook has no timeout")
		}
		got = time.Until(dl)
		return nil
	}
	c.cfg.HookTimeout = time.Hour
	stop(c, guestlink.StopSettings{Quiesce: true, Hook: "/x", WatchdogSeconds: 60})
	if got > 31*time.Second || got < 25*time.Second {
		t.Fatalf("hook timeout %v", got)
	}
	_ = r
}

func TestHandleRunsAStopCommandAndAnswersWithItsReport(t *testing.T) {
	r, c := newRig()
	s := full
	var sent []guestlink.Report
	rep := c.Handle(context.Background(), guestlink.Command{Op: guestlink.OpStop, Stop: &s}, func(x guestlink.Report) { sent = append(sent, x) })
	if !rep.Final || !slices.Contains(r.seen(), "power-off") || len(sent) == 0 {
		t.Fatalf("report %+v calls %v", rep, r.seen())
	}
}

func TestHandleRefusesAStopCommandWithNoSettings(t *testing.T) {
	r, c := newRig()
	rep := c.Handle(context.Background(), guestlink.Command{Op: guestlink.OpStop}, nil)
	if rep.Error == "" || rep.Final || len(r.seen()) != 0 {
		t.Fatalf("a stop with no settings must change nothing: %+v %v", rep, r.seen())
	}
}

func TestHandleRefusesAStopWithNoWatchdog(t *testing.T) {
	r, c := newRig()
	s := guestlink.StopSettings{Fence: true, Quiesce: true}
	rep := c.Handle(context.Background(), guestlink.Command{Op: guestlink.OpStop, Stop: &s}, nil)
	if rep.Error == "" || len(r.seen()) != 0 {
		t.Fatalf("a frozen source with no watchdog could never be thawed: %+v %v", rep, r.seen())
	}
}

func TestHandleReleaseSaysSoWhenAThawFails(t *testing.T) {
	r, c := newRig()
	r.thawErr = errors.New("EBUSY")
	r.onFinal = func() {
		rep := c.Handle(context.Background(), guestlink.Command{Op: guestlink.OpRelease}, nil)
		if !strings.Contains(rep.Error, "EBUSY") {
			t.Fatalf("report %+v", rep)
		}
	}
	r.finalErr = errors.New("x")
	stop(c, full)
}

func TestHandleTakesNoOtherCommand(t *testing.T) {
	_, c := newRig()
	if rep := c.Handle(context.Background(), guestlink.Command{Op: guestlink.OpPass}, nil); rep.Error == "" {
		t.Fatal("expected an error")
	}
}
