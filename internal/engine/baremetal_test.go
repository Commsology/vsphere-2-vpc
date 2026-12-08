package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc/nfctest"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

func ledgerState(rec store.Record, typ, name string) string {
	for _, e := range rec.Ledger.Entries {
		if e.Type == typ && e.Name == name {
			return e.State
		}
	}
	return ""
}

func TestBareMetalColdMoveRunsItsOwnSteps(t *testing.T) {
	w, e := newBMWorld(t)
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("move: %v (%+v)", err, rec.Outcome)
	}
	want := "1-plan-check 2-bm-order 3-bm-ram 4-snapshot 5-copy 7-bm-check 8-bm-convert 9-bm-restart 10-bm-confirm 11-bm-finish"
	if got := strings.Join(stepNames(rec), " "); got != want {
		t.Fatalf("steps %q, want %q", got, want)
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	// no virtual server and no volume: the guest runs on the server, which stays with its address
	for _, c := range []string{"CreateStockInstance", "CreateTarget", "AttachVolume"} {
		if w.count(c) != 0 {
			t.Fatalf("a bare metal move called %s: %v", c, w.calls)
		}
	}
	if got := w.bm.serverNames(); len(got) != 1 || got[0] != bmServerName {
		t.Fatalf("servers left %v, want the moved server only", got)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if s := ledgerState(rec, store.LedgerBareMetalServer, bmServerName); s != store.EntryKept {
		t.Fatalf("server ledger state %q, want kept", s)
	}
	if s := ledgerState(rec, "reserved-ip", "v2v-t-r1-ip"); s != store.EntryKept {
		t.Fatalf("reserved IP ledger state %q, want kept", s)
	}
	if rec.Outcome.TargetInstanceID != "bm-1" || rec.Outcome.TargetIP != "10.0.0.50" {
		t.Fatalf("outcome names server %q at %q", rec.Outcome.TargetInstanceID, rec.Outcome.TargetIP)
	}
	// the server was ordered with the image's id, the move's RSA key, the reserved address and the plan's tags
	if w.bm.spec.Image != "img-ubuntu" || w.bm.spec.KeyID == "" || w.bm.spec.Placement.ReservedIPID == "" || w.bm.spec.Profile != "mx3d-metal-24x192" {
		t.Fatalf("order %+v", w.bm.spec)
	}
	if rec.BareMetal == nil || rec.BareMetal.ServerID != "bm-1" || rec.BareMetal.ImageID != "img-ubuntu" {
		t.Fatalf("record %+v", rec.BareMetal)
	}
	if len(w.bw.starts) != 1 || w.bw.starts[0].IP != "10.0.0.50" || w.bw.starts[0].Login != "root" ||
		string(w.bw.keys[0]) != "rsa-private" || string(w.bw.agents[0]) != "agent-binary" {
		t.Fatalf("server started as %+v", w.bw.starts)
	}
	if len(w.bw.fixes) != 1 || !w.bw.fixes[0].BareMetal {
		t.Fatalf("guest fixes %+v, want the bare metal fixes", w.bw.fixes)
	}
	mustBefore(t, w.world, "ReserveIP", "CreateKey")
	mustBefore(t, w.world, "CreateKey", "CreateBareMetal")
	mustBefore(t, w.world, "CreateBareMetal", "CreateWorker")
	mustBefore(t, w.world, "StartServer", "AttachDrives")
	mustBefore(t, w.world, "AttachDrives", "Prepare")
	mustBefore(t, w.world, "BareMetalCheck", "WriteHead")
	mustBefore(t, w.world, "WriteHead", "StartInPlace")
	mustBefore(t, w.world, "FixGuest", "DetachDrives")
	mustBefore(t, w.world, "DetachDrives", "StopAgent")
	mustBefore(t, w.world, "StopAgent", "ConsoleOpen")
	mustBefore(t, w.world, "ConsoleOpen", "RestartBareMetal")
	mustBefore(t, w.world, "RestartBareMetal", "Probe:10.0.0.50:22")
	mustBefore(t, w.world, "Probe:10.0.0.50:22", "ConsoleClose")
	mustBefore(t, w.world, "ConsoleClose", "DeleteInstance:worker")
	if w.count("DeleteBareMetal") != 0 || w.count("StopBareMetal") != 0 {
		t.Fatalf("a successful move stopped or deleted its server: %v", w.calls)
	}
}

// The order comes first and a refused order makes nothing else, so a profile without capacity costs nothing (D120).
func TestBareMetalOrderRefusedMakesNoWorker(t *testing.T) {
	w, e := newBMWorld(t)
	w.fail["CreateBareMetal"] = errors.New("cannot_start_capacity: no capacity for profile mx3d-metal-24x192")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "2-bm-order" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("CreateWorker") != 0 {
		t.Fatalf("a worker was made for a server that was not ordered: %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// The worker is made while the server comes up, not after it.
func TestBareMetalWorkerIsMadeWhileTheServerStarts(t *testing.T) {
	w, e := newBMWorld(t)
	gate := make(chan struct{})
	w.block["WaitBareMetalRunning"] = gate
	w.vpc.onCreate = func(call string) {
		if call == "CreateWorker" {
			close(gate)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.Move(context.Background(), bmTestPlan(), Options{})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("the worker waited for the server to run")
	}
}

// Acceptance 6: the drive ends are zeroed (by StartServer) before any copy, every copy writes the joined device, and the
// held-back first MiB reaches the drive only at conversion.
func TestBareMetalFirstMiBReachesTheDriveOnlyAtConversion(t *testing.T) {
	w, e := newBMWorld(t)
	if _, err := e.Move(context.Background(), bmTestPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	mustBefore(t, w.world, "StartServer", "StartReader")
	for _, j := range w.bw.copyJobs() {
		if !strings.HasPrefix(j.Device, "/dev/bmd") {
			t.Fatalf("a reader wrote %s, not the joined device", j.Device)
		}
	}
	if n := w.count("WriteHead"); n != 1 {
		t.Fatalf("WriteHead ran %d times", n)
	}
	last := -1
	for i, c := range w.calls {
		if strings.HasPrefix(c, "ReaderStatus:") {
			last = i
		}
	}
	if head := w.index("WriteHead"); head < last {
		t.Fatalf("the first MiB was written before the last copy finished: %v", w.calls)
	}
}

// Acceptance 7: nothing writes to the server's drives between the last copy and the conversion's own first write.
func TestBareMetalNothingWritesBetweenTheCopyAndTheConversion(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.facts.HasIonic = false
	w.bw.facts.PackageAvailable = map[string]bool{"linux-modules-extra-6.8.0-139-generic": true}
	w.bw.pkgs = []worker.DriverPackage{{Name: "linux-modules-extra-6.8.0-139-generic", Version: "6.8.0-139.1", File: "a.deb"}}
	booted := w.bw.facts
	booted.HasIonic = true
	w.bw.onFix = func() { w.bw.facts = booted }
	if _, err := e.Move(context.Background(), bmTestPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	writes := map[string]bool{"StartReader": true, "StartServer": true, "WriteHead": true, "StartInPlace": true, "FixGuest": true, "Flush": true, "FixWindowsGuest": true}
	lastCopy := -1
	for i, c := range w.calls {
		if c == "StartReader" {
			lastCopy = i
		}
	}
	head := w.index("WriteHead")
	if lastCopy < 0 || head < lastCopy {
		t.Fatalf("calls %v", w.calls)
	}
	for _, c := range w.calls[lastCopy+1 : head] {
		if writes[c] {
			t.Fatalf("%s wrote between the last copy and the conversion: %v", c, w.calls)
		}
	}
	if w.index("FetchDriverPackages") > head {
		t.Fatalf("the driver packages were fetched after the conversion started: %v", w.calls)
	}
}

// Every source disk's gaps are written as zeros on bare metal, data disks and NFS disks too: the server's drives hold the
// stock image's old data, not zeros (issue #364).
func TestBareMetalCopyZeroFillsEveryGap(t *testing.T) {
	w, e := newBMWorld(t)
	w.source.changes = map[int32]vsphere.Changes{
		2000: areas(vsphere.Area{Offset: mib, Length: 3 * mib}, vsphere.Area{Offset: 10 * mib, Length: mib}),
		2001: areas(vsphere.Area{Offset: 2 * mib, Length: 2 * mib}),
	}
	if _, err := e.Move(context.Background(), bmTestPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	jobs := w.bw.copyJobs()
	if len(jobs) != 2 {
		t.Fatalf("copy jobs %+v", jobs)
	}
	for _, j := range jobs {
		copyOntoOldDrive(t, j)
	}
}

// copyOntoOldDrive runs the real reader with the job's choice of what to read and what to zero, from a source disk that
// holds data in the job's areas and zeros elsewhere, onto a drive full of old data; then it compares the whole disk as
// the byte-for-byte check (D33) does. Up to the source disk's size, the drive must equal the source.
func copyOntoOldDrive(t *testing.T, j reader.Job) {
	t.Helper()
	const size = 16 * mib
	src := make([]byte, size)
	for _, a := range j.Areas {
		if _, err := rand.Read(src[a.Offset : a.Offset+a.Length]); err != nil {
			t.Fatal(err)
		}
	}
	srv := nfctest.NewServer(t)
	const path = "[ds] vm/disk.vmdk"
	srv.AddDisk(path, src)
	ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		tk := srv.IssueTicket()
		json.NewEncoder(rw).Encode(nfc.Ticket{Host: "esx.test", Port: tk.Port, SessionID: tk.SessionID, SSLThumbprint: tk.SSLThumbprint, Service: tk.Service})
	}))
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	dev, err := os.OpenFile(filepath.Join(dir, "drive"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dev.Close() })
	if _, err := dev.WriteAt(bytes.Repeat([]byte{0xAA}, int(size+mib)), 0); err != nil {
		t.Fatal(err)
	}
	run := func(job reader.Job) reader.Status {
		job.Path, job.Size, job.TicketURL, job.Token = path, size, ts.URL, ""
		job.StatusFile, job.ESXiHosts, job.Connections = filepath.Join(dir, "status.json"), map[string]string{"esx.test": "127.0.0.1"}, 2
		if err := reader.Run(context.Background(), job, nfc.Open, dev); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(job.StatusFile)
		if err != nil {
			t.Fatal(err)
		}
		var st reader.Status
		if err := json.Unmarshal(b, &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	run(j)
	got, err := os.ReadFile(dev.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:size], src) {
		t.Fatalf("disk %s: the drive does not equal the source after the first copy; a gap kept the drive's old data", j.Device)
	}
	if st := run(reader.Job{Whole: true, Compare: true}); st.Differ != 0 {
		t.Fatalf("disk %s: the byte-for-byte check found %d bytes that differ", j.Device, st.Differ)
	}
}

// A cold move onto bare metal compares its boot disk with the source before the first MiB is written, since there is
// no later pass to correct it; a difference fails the move and the server is deleted.
func TestBareMetalBootDiskIsComparedBeforeConversion(t *testing.T) {
	w, e := newBMWorld(t)
	if _, err := e.Move(context.Background(), bmTestPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	var compared []reader.Job
	for _, j := range w.bw.jobs {
		if j.Compare {
			compared = append(compared, j)
		}
	}
	if len(compared) != 1 || compared[0].Device != "/dev/bmd0" || !compared[0].Whole {
		t.Fatalf("compare readers %+v, want the boot disk read whole", compared)
	}
	mustBefore(t, w.world, "StartCompare", "WriteHead")

	w2, e2 := newBMWorld(t)
	w2.bw.differ = 512
	rec, err := e2.Move(context.Background(), bmTestPlan(), Options{})
	if help.CodeOf(err) != "bm-copy-differs" || rec.Outcome.FailedStep != "5-copy" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w2.count("WriteHead") != 0 || len(w2.bm.serverNames()) != 0 {
		t.Fatalf("calls %v, servers %v", w2.calls, w2.bm.serverNames())
	}
}

// A refused after-first-copy check deletes the server at once and leaves the source alone (D133).
func TestBareMetalCheckRefusalDeletesTheServer(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.facts.EFI = "none"
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if rec.Outcome.FailedStep != "7-bm-check" || !strings.Contains(strings.Join(codesIn(err), ","), "bm-no-efi-partition") {
		t.Fatalf("err %v (%v), outcome %+v", err, codesIn(err), rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if w.source.powerOns != 0 || len(w.source.finished) != 1 {
		t.Fatalf("source power-ons %d, finished %d", w.source.powerOns, len(w.source.finished))
	}
	if w.count("WriteHead") != 0 || w.count("StartInPlace") != 0 {
		t.Fatalf("the target was written after a refused check: %v", w.calls)
	}
}

// A cancel before the switchover deletes the server at once (D133).
func TestBareMetalCancelDuringTheCopyDeletesTheServer(t *testing.T) {
	w, e := newBMWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.source.onPrepare = cancel
	rec, err := e.Move(ctx, bmTestPlan(), Options{})
	if !errors.Is(err, context.Canceled) || rec.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// A server that failed its confirm step is kept stopped (bmkept_test.go), with its console saved.
func TestBareMetalFailedConfirmSavesTheConsoleAndKeepsTheServer(t *testing.T) {
	w, e := newBMWorld(t)
	w.probeErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "10-bm-confirm" || rec.Outcome.ErrorCode != "target-not-answering" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.bm.serverNames(); len(got) != 1 {
		t.Fatalf("servers %v, want the failed server kept", got)
	}
	saved, rerr := os.ReadFile(filepath.Join(w.st.Dir(), "moves", rec.ID, store.ConsoleFile))
	if rerr != nil || !strings.Contains(string(saved), "login:") {
		t.Fatalf("console not saved: %v %q", rerr, saved)
	}
	if len(w.consoles) != 1 || !w.consoles[0].closed {
		t.Fatalf("console sessions %+v", w.consoles)
	}
}

// A guest whose kernel lacks the driver gets the packages fetched before switchover, installed with the bare metal
// fixes, and checked in the kernel it boots.
func TestBareMetalDriverIsFetchedEarlyAndInstalledAtConversion(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.facts.HasIonic = false
	w.bw.facts.PackageAvailable = map[string]bool{"linux-modules-extra-6.8.0-139-generic": true}
	w.bw.pkgs = []worker.DriverPackage{{Name: "linux-modules-extra-6.8.0-139-generic", Version: "6.8.0-139.1", File: "a.deb"}}
	booted := w.bw.facts
	booted.HasIonic = true
	w.bw.onFix = func() { w.bw.facts = booted }
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	if len(w.bw.fixes) != 1 || w.bw.fixes[0].Driver == nil || len(w.bw.fixes[0].Driver.Packages) != 1 {
		t.Fatalf("fixes %+v", w.bw.fixes)
	}
	if rec.BareMetal == nil || rec.BareMetal.Driver == nil || rec.BareMetal.Driver.BootKernel == "" {
		t.Fatalf("record %+v", rec.BareMetal)
	}
	mustBefore(t, w.world, "FetchDriverPackages", "WriteHead")
	if w.bw.checks != 2 {
		t.Fatalf("BareMetalCheck ran %d times, want after the first copy and after the fixes", w.bw.checks)
	}
}

// The disk's system is compared with the plan's guest, not with the image the server was ordered with: a Debian guest
// is ordered on Ubuntu 24.04 (D121).
func TestBareMetalGuestIsComparedWithThePlanNotTheImage(t *testing.T) {
	w, e := newBMWorld(t)
	p := bmTestPlan()
	p.Guest.OS, p.Guest.OSSystem, p.Guest.OSVersion = "Debian GNU/Linux 12 (64-bit)", "debian", "12"
	p.Target.BareMetal.NICDriver = plan.NICNewerKernel
	w.bw.fakeWorker.guest = worker.GuestOS{Distro: "debian", Product: "Debian GNU/Linux 12 (bookworm)", Major: 12}
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	w2, e2 := newBMWorld(t)
	w2.bw.fakeWorker.guest = worker.GuestOS{Distro: "debian", Product: "Debian GNU/Linux 12 (bookworm)", Major: 12}
	if _, err := e2.Move(context.Background(), bmTestPlan(), Options{}); help.CodeOf(err) != "bm-guest-os-disk-mismatch" {
		t.Fatalf("a Debian disk under an Ubuntu plan: %v", err)
	}
}

// A server that restarted during the copy is stopped, reinitialized with its image, run from RAM again and copied in
// full; the source runs on (spec 3.5, D123).
func TestBareMetalServerRestartedDuringTheCopyIsCopiedAgain(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.readerErr = map[string]string{"bmd0": "nbd: connection lost"}
	w.bw.drivesErr = worker.ErrServerUnreachable
	w.bw.onCheckDrives = func() {
		w.bw.readerErr = nil
		w.bw.drivesErr = nil
		w.bw.onCheckDrives = nil
	}
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	if len(w.bm.reinit) != 1 || !strings.HasPrefix(w.bm.reinit[0], "bm-1|img-ubuntu|") {
		t.Fatalf("reinitialized %v", w.bm.reinit)
	}
	if len(w.bw.starts) != 2 || len(w.bw.attached) != 2 || len(w.bw.copyJobs()) != 4 {
		t.Fatalf("starts %d, attaches %d, copies %d", len(w.bw.starts), len(w.bw.attached), len(w.bw.copyJobs()))
	}
	if rec.BareMetal == nil || !rec.BareMetal.RestartedDuringCopy {
		t.Fatalf("record %+v", rec.BareMetal)
	}
	if !strings.Contains(strings.Join(rec.Warnings, "\n"), "restarted during the copy") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
	mustBefore(t, w.world, "StopReaders", "DetachDrives")
	mustBefore(t, w.world, "DetachDrives", "StopBareMetal")
	mustBefore(t, w.world, "StopBareMetal", "ReinitializeBareMetal")
}

// #413: a copy that fails with an input/output error on the target device while the first look at the server finds
// only a broken connection (not yet "no SSH answer") is looked at again; the server then stops answering, so it is
// reinitialized and copied again.
func TestBareMetalServerThatStopsAnsweringAfterTheCopyFailedIsReinitialized(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.readerErr = map[string]string{"bmd0": "sync device: sync /dev/bmd0: input/output error"}
	w.bw.drivesErr = errors.New("the drives of the server at 10.0.0.50 cannot all be reached: the SSH forward for drive 0 is down")
	calls := 0
	w.bw.onCheckDrives = func() {
		calls++
		switch calls {
		case 1:
			w.bw.drivesErr = worker.ErrServerUnreachable
		case 2:
			w.bw.readerErr, w.bw.drivesErr, w.bw.onCheckDrives = nil, nil, nil
		}
	}
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	if len(w.bm.reinit) != 1 || rec.BareMetal == nil || !rec.BareMetal.RestartedDuringCopy {
		t.Fatalf("reinit %v, record %+v", w.bm.reinit, rec.BareMetal)
	}
}

// A server that answers SSH but whose drives stay unreachable is not a restart: the copy failure stands.
func TestBareMetalDrivesThatStayDownWithTheServerAnsweringIsACopyFailure(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.readerErr = map[string]string{"bmd0": "sync device: sync /dev/bmd0: input/output error"}
	w.bw.drivesErr = errors.New("the drives of the server at 10.0.0.50 cannot all be reached: the copy agent is not running on the server")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if help.CodeOf(err) != "reader-failed" || rec.Outcome.FailedStep != "5-copy" || len(w.bm.reinit) != 0 {
		t.Fatalf("err %v, outcome %+v, reinit %v", err, rec.Outcome, w.bm.reinit)
	}
}

// A second restart during the copy fails the move, and the server is deleted.
func TestBareMetalServerRestartedTwiceFails(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.readerErr = map[string]string{"bmd0": "nbd: connection lost"}
	w.bw.drivesErr = worker.ErrServerUnreachable
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if help.CodeOf(err) != "bm-server-restarted-again" || rec.Outcome.FailedStep != "5-copy" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if len(w.bm.reinit) != 1 || len(w.bm.serverNames()) != 0 {
		t.Fatalf("reinit %v, servers %v", w.bm.reinit, w.bm.serverNames())
	}
}

// A copy that fails while the server still answers is a copy failure, not a restart.
func TestBareMetalCopyFailureWithTheServerUpIsNotARestart(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.readerErr = map[string]string{"bmd1": "write: no space left"}
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if help.CodeOf(err) != "reader-failed" || rec.Outcome.FailedStep != "5-copy" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if len(w.bm.reinit) != 0 {
		t.Fatalf("reinitialized %v", w.bm.reinit)
	}
}

func TestBareMetalRunFromRAMRetryIsRecorded(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.releaseRetried = true
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if rec.BareMetal == nil || !rec.BareMetal.RAMRetried {
		t.Fatalf("record %+v", rec.BareMetal)
	}
}

func TestBareMetalPlanStepRefusals(t *testing.T) {
	cases := []struct {
		name string
		set  func(*bmWorld, *Engine, *plan.Plan)
		code string
	}{
		{"no bare metal client", func(w *bmWorld, e *Engine, p *plan.Plan) { e.d.BareMetal = nil }, "bm-not-available"},
		{"no agent", func(w *bmWorld, e *Engine, p *plan.Plan) { e.d.Agent = nil }, "agent-not-embedded"},
		{"name in use", func(w *bmWorld, e *Engine, p *plan.Plan) { w.bm.taken = map[string]bool{bmServerName: true} }, "target-name-in-use"},
		{"VM on", func(w *bmWorld, e *Engine, p *plan.Plan) { w.source.info.PowerState = "poweredOn" }, "vm-powered-on"},
		{"static check", func(w *bmWorld, e *Engine, p *plan.Plan) { p.Target.BareMetal.Disks[1].Drive = 0 }, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, e := newBMWorld(t)
			p := bmTestPlan()
			c.set(w, e, &p)
			rec, err := e.Move(context.Background(), p, Options{})
			if err == nil || rec.Outcome.FailedStep != "1-plan-check" || (c.code != "" && help.CodeOf(err) != c.code) {
				t.Fatalf("err %v (%s), outcome %+v", err, help.CodeOf(err), rec.Outcome)
			}
			if w.count("CreateBareMetal") != 0 || w.count("CreateWorker") != 0 {
				t.Fatalf("calls %v", w.calls)
			}
		})
	}
}

func TestBareMetalNeedsAWorkerThatReachesTheDrives(t *testing.T) {
	w, e := newBMWorld(t)
	e.d.Dial = func(ip string, kp worker.KeyPair) Worker { return w.bw.fakeWorker }
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if help.CodeOf(err) != "worker-no-bm-support" || rec.Outcome.FailedStep != "3-bm-ram" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if len(w.bm.serverNames()) != 0 {
		t.Fatalf("servers left %v", w.bm.serverNames())
	}
}

// stoppedBMRecord is a bare metal move's record as a control process that stopped in step stopped leaves it, with the
// steps up to it and every resource still open.
func stoppedBMRecord(t *testing.T, w *bmWorld, e *Engine, steps int) store.Record {
	t.Helper()
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	rec.Steps = rec.Steps[:steps]
	rec.Step = rec.Steps[steps-1].Name
	rec.Steps[steps-1].End = time.Time{}
	for i := range rec.Ledger.Entries {
		if rec.Ledger.Entries[i].State != store.EntryKept || steps < 9 {
			rec.Ledger.Entries[i].State = store.EntryCreated
		}
	}
	w.vpc.mu.Lock()
	w.vpc.insts["inst-worker"] = &finst{id: "inst-worker", name: "v2v-t-r1-worker", kind: "worker"}
	w.vpc.mu.Unlock()
	for i, en := range rec.Ledger.Entries {
		if en.Type == "instance" {
			rec.Ledger.Entries[i].ID = "inst-worker"
		}
	}
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// A bare metal move is not continued by a new control process: its drives were reached through the stopped process's
// worker session. Before its confirm step passed, the move ends failed and everything it made is removed, the server
// first, so no server is left billing (D133).
func TestBareMetalMoveStoppedBeforeConfirmIsTidiedOnResume(t *testing.T) {
	w, e := newBMWorld(t)
	rec := stoppedBMRecord(t, w, e, 7)
	got, err := e.Resume(context.Background(), rec.ID, Options{})
	if help.CodeOf(err) != "bm-move-interrupted" || got.Outcome.Status != store.StatusFailed || got.Outcome.ErrorCode != "bm-move-interrupted" {
		t.Fatalf("err %v, outcome %+v", err, got.Outcome)
	}
	if w.count("StartInPlace") != 1 {
		t.Fatalf("the resume converted again: %v", w.calls)
	}
	if servers := w.bm.serverNames(); len(servers) != 0 {
		t.Fatalf("servers left %v", servers)
	}
	if left := w.vpc.leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestBareMetalMoveCancelledWhileStoppedIsTidied(t *testing.T) {
	w, e := newBMWorld(t)
	rec := stoppedBMRecord(t, w, e, 5)
	if err := w.st.SetRequest(rec.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	got, err := e.Resume(context.Background(), rec.ID, Options{})
	if !errors.Is(err, context.Canceled) || got.Outcome.ErrorCode != "move-cancelled" {
		t.Fatalf("err %v, outcome %+v", err, got.Outcome)
	}
	if servers := w.bm.serverNames(); len(servers) != 0 {
		t.Fatalf("servers left %v", servers)
	}
}

// A move whose server passed its confirm step is finished, the server kept, with or without a cancel (D50).
func TestBareMetalMoveStoppedAfterConfirmIsFinishedOnResume(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		w, e := newBMWorld(t)
		rec := stoppedBMRecord(t, w, e, 10)
		if cancel {
			if err := w.st.SetRequest(rec.ID, "cancel"); err != nil {
				t.Fatal(err)
			}
		}
		got, err := e.Resume(context.Background(), rec.ID, Options{})
		if err != nil || got.Outcome.Status != store.StatusSucceeded {
			t.Fatalf("cancel %v: err %v, outcome %+v", cancel, err, got.Outcome)
		}
		if servers := w.bm.serverNames(); len(servers) != 1 {
			t.Fatalf("cancel %v: servers %v", cancel, servers)
		}
	}
}

// The server's delete has its own limit, long enough for VPC's stop and the 20 minutes of retries (spec 3.9), and is
// not cut short by the tidy-up's.
func TestBareMetalServerDeleteHasItsOwnLimit(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.facts.EFI = "none"
	if _, err := e.Move(context.Background(), bmTestPlan(), Options{}); err == nil {
		t.Fatal("want the check to fail")
	}
	if w.bm.deleteLeft < 20*time.Minute {
		t.Fatalf("the delete had %v left", w.bm.deleteLeft)
	}
	if i, j := w.index("DeleteBareMetal"), w.index("DeleteInstance:worker"); i > j {
		t.Fatalf("the worker was deleted before the server: %v", w.calls)
	}
}

func TestTidyDeletesABareMetalServer(t *testing.T) {
	w, e := newBMWorld(t)
	w.fail["StartServer"] = errors.New("ssh: no answer")
	rec, _ := e.Move(context.Background(), bmTestPlan(), Options{})
	// the move tidied up already; put the server back as a crash would have left it
	w.bm.servers["bm-1"] = &fbm{id: "bm-1", name: bmServerName}
	rec.Outcome = store.Outcome{Status: store.StatusRunning}
	for i := range rec.Ledger.Entries {
		if rec.Ledger.Entries[i].Type == store.LedgerBareMetalServer {
			rec.Ledger.Entries[i].State = store.EntryCreated
		}
	}
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := e.Tidy(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := w.bm.serverNames(); len(got) != 0 {
		t.Fatalf("servers left %v", got)
	}
}

// A move stopped inside its snapshot step may have taken the snapshot, and switched tracking on, before the record says
// so: its tidy-up asks vCenter to put the source back.
func TestBareMetalMoveStoppedInItsSnapshotStepPutsTheSourceBack(t *testing.T) {
	w, e := newBMWorld(t)
	rec := stoppedBMRecord(t, w, e, 4)
	rec.Snapshot = nil
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	finished := len(w.source.finished)
	if _, err := e.Resume(context.Background(), rec.ID, Options{}); help.CodeOf(err) != "bm-move-interrupted" {
		t.Fatalf("resume: %v", err)
	}
	if len(w.source.finished) != finished+1 {
		t.Fatalf("the source was not put back: finished %d times before, %d after", finished, len(w.source.finished))
	}
}

// A server that fails to start cancels the worker that is being made with it.
func TestBareMetalServerFailureCancelsTheWorkerBeingMade(t *testing.T) {
	w, e := newBMWorld(t)
	w.fail["WaitBareMetalRunning"] = errors.New("the server failed: cannot_start_capacity")
	w.vpc.waitHonoursCancel = true
	w.vpc.onCreate = func(call string) {
		if call != "CreateWorker" {
			return
		}
		for w.index("WaitBareMetalRunning") < 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // the failure has cancelled the step's context by now
	}
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "2-bm-order" || !strings.Contains(err.Error(), "cannot_start_capacity") {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("WaitReady") != 0 {
		t.Fatalf("the worker was still made ready after the server failed: %v", w.calls)
	}
	if left := w.vpc.leftovers(); len(left) != 0 || len(w.bm.serverNames()) != 0 {
		t.Fatalf("left behind: %v %v", left, w.bm.serverNames())
	}
}

// Spec 3.10: the record holds what the move chose and saw, so the web page, status and an export can show it.
func TestBareMetalRecordHoldsTheProfileImageLicencePriceAndTimes(t *testing.T) {
	w, e := newBMWorld(t)
	w.bm.price = vpc.Price{USDPerHour: 2.5, Known: true}
	pl := bmTestPlan()
	rec, err := e.Move(context.Background(), pl, Options{})
	if err != nil {
		t.Fatal(err)
	}
	b := rec.BareMetal
	if b == nil || b.Profile != pl.Target.Profile || b.ImageName != pl.Target.StockImage || b.Licence != pl.Guest.LicenceMode() {
		t.Fatalf("record %+v", b)
	}
	if !b.HourlyKnown || b.HourlyUSD != 2.5 {
		t.Fatalf("price %v known %v", b.HourlyUSD, b.HourlyKnown)
	}
	if b.Ordered.IsZero() || b.Running.IsZero() || b.Running.Before(b.Ordered) {
		t.Fatalf("ordered %v running %v", b.Ordered, b.Running)
	}
	if b.ConsolePath != store.ConsoleFile {
		t.Fatalf("console path %q", b.ConsolePath)
	}
	if !b.Deleted.IsZero() {
		t.Fatalf("a kept server has a delete time %v", b.Deleted)
	}
}

func TestBareMetalRecordHasNoPriceWhenTheCatalogGivesNone(t *testing.T) {
	_, e := newBMWorld(t)
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if rec.BareMetal.HourlyKnown || rec.BareMetal.HourlyUSD != 0 {
		t.Fatalf("record %+v", rec.BareMetal)
	}
}

func TestBareMetalRecordHasTheDeleteTimeOfAServerTheMoveDeleted(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.facts.EFI = "none"
	rec, _ := e.Move(context.Background(), bmTestPlan(), Options{})
	if rec.BareMetal == nil || rec.BareMetal.Deleted.IsZero() || rec.BareMetal.Deleted.Before(rec.BareMetal.Ordered) {
		t.Fatalf("record %+v", rec.BareMetal)
	}
}

// D141 to D145: a server ordered with an image other than Ubuntu starts the tool's environment by kexec, logging in
// first as the image's user; the drives are then attached as root.
func TestBareMetalRHELImageStartsByKexecAndAttachesAsRoot(t *testing.T) {
	w, e := newBMWorld(t)
	p := rhelImagePlan(w)
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	if len(w.bw.starts) != 1 || !w.bw.starts[0].Kexec || w.bw.starts[0].Login != "vpcuser" {
		t.Fatalf("started as %+v", w.bw.starts)
	}
	if len(w.bw.attachedTo) != 1 || w.bw.attachedTo[0].Login != "root" {
		t.Fatalf("attached as %+v", w.bw.attachedTo)
	}
	w2, e2 := newBMWorld(t)
	if _, err := e2.Move(context.Background(), bmTestPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	if w2.bw.starts[0].Kexec {
		t.Fatal("the Ubuntu image started by kexec")
	}
}

// D146: an environment that did not come up is recovered once by a reinitialize with the server's image.
func TestBareMetalEnvironmentNotUpIsReinitializedOnce(t *testing.T) {
	w, e := newBMWorld(t)
	p := rhelImagePlan(w)
	w.bw.startErrs = []error{worker.ErrEnvNotUp}
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	if len(w.bm.reinit) != 1 || len(w.bw.starts) != 2 || len(w.bw.attached) != 1 {
		t.Fatalf("reinit %v, starts %d, attaches %d", w.bm.reinit, len(w.bw.starts), len(w.bw.attached))
	}
	if !strings.Contains(strings.Join(rec.Notes, "\n"), "did not come up") {
		t.Fatalf("notes %v", rec.Notes)
	}
	if rec.BareMetal == nil || rec.BareMetal.RestartedDuringCopy {
		t.Fatalf("record %+v", rec.BareMetal)
	}
	mustBefore(t, w.world, "StopBareMetal", "ReinitializeBareMetal")
}

// D146: a second failure fails the step, and the server is deleted (D140).
func TestBareMetalEnvironmentNotUpTwiceFailsAndDeletesTheServer(t *testing.T) {
	w, e := newBMWorld(t)
	p := rhelImagePlan(w)
	w.bw.startErrs = []error{worker.ErrEnvNotUp, worker.ErrEnvNotUp}
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil || rec.Outcome.FailedStep != "3-bm-ram" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if len(w.bm.reinit) != 1 || len(w.bm.serverNames()) != 0 {
		t.Fatalf("reinit %v, servers %v", w.bm.reinit, w.bm.serverNames())
	}
}

// rhelImagePlan is the test plan ordered with IBM's RHEL 9 image, which the world's cloud then offers.
func rhelImagePlan(w *bmWorld) plan.Plan {
	w.bm.images = append(w.bm.images, vpc.BareMetalImage{ID: "img-rhel", Name: "ibm-redhat-9-8-minimal-amd64-5", OS: "red-9-amd64"})
	p := bmTestPlan()
	p.Target.StockImage = "ibm-redhat-9-8-minimal-amd64-5"
	return p
}

// The confirm step passes only when the address is answered by the guest, not by the stock image's RAM environment that
// answers the same address until the server has restarted (#417).
func TestBareMetalConfirmWaitsForTheGuestsHostKey(t *testing.T) {
	w, e := newBMWorld(t)
	w.ramKeyPolls = 3
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if got := w.count("HostKey:10.0.0.50:22"); got < 5 {
		t.Fatalf("%d host key reads, want the one before the restart and at least four after it: %v", got, w.calls)
	}
	mustBefore(t, w.world, "HostKey:10.0.0.50:22", "RestartBareMetal")
}

func TestBareMetalConfirmFailsWhenTheStockImageKeepsAnswering(t *testing.T) {
	w, e := newBMWorld(t)
	w.ramKeyPolls = 1 << 30
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "10-bm-confirm" || rec.Outcome.ErrorCode != "target-not-answering" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
}

// With no host key read from the stock image there is nothing to tell it from the guest, so the move stops before the
// restart, while the source can still be powered on and nothing has run on the server.
func TestBareMetalRestartIsRefusedWhenTheStockImageKeyCannotBeRead(t *testing.T) {
	w, e := newBMWorld(t)
	w.hostKeyErr = errors.New("connection refused")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil || rec.Outcome.FailedStep != "9-bm-restart" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("RestartBareMetal") != 0 {
		t.Fatalf("the server was restarted: %v", w.calls)
	}
}

// The controller ends a console session when the host power-cycles (#424); the confirm step opens another and keeps both
// parts, so the saved console holds the guest's boot.
func TestBareMetalConfirmReopensAConsoleThatEndedAtTheRestart(t *testing.T) {
	w, e := newBMWorld(t)
	w.firstConsoleEnds = true
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("ConsoleOpen") != 2 || len(w.consoles) != 2 || !w.consoles[0].closed || !w.consoles[1].closed {
		t.Fatalf("console sessions %+v, calls %v", w.consoles, w.calls)
	}
	saved, rerr := os.ReadFile(filepath.Join(w.st.Dir(), "moves", rec.ID, store.ConsoleFile))
	if rerr != nil || !strings.Contains(string(saved), "system> console 1") || !strings.Contains(string(saved), "login:") {
		t.Fatalf("saved console %v %q", rerr, saved)
	}
	if rec.BareMetal == nil || !rec.BareMetal.PromptSeen || !rec.BareMetal.DriverLoadSeen {
		t.Fatalf("record %+v", rec.BareMetal)
	}
}

// A console that ended and cannot be opened again does not fail the move; the summary says the session ended.
func TestBareMetalConfirmSaysWhenTheConsoleEndedAndCouldNotBeReopened(t *testing.T) {
	w, e := newBMWorld(t)
	w.firstConsoleEnds, w.reopenErr = true, errors.New("websocket: bad handshake")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	found := false
	for _, n := range rec.Notes {
		if strings.Contains(n, "ended at the restart") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no console-ended note in %+v", rec.Notes)
	}
}

// The range of each drive past its source disk is discarded while the copy runs, never before or after it (#418):
// the fake waits until the copy's reader has been polled again, which a discard run before the copy could not see.
func TestBareMetalDiscardPastTheSourceRunsDuringTheCopy(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.discardDuringCopy = true
	p := bmTestPlan()
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	if len(w.bw.discards) != 1 || !w.bw.discardSawCopy {
		t.Fatalf("discards %d, saw the copy running %v", len(w.bw.discards), w.bw.discardSawCopy)
	}
	d := w.bw.discards[0]
	if len(d.srv.Drives) != 2 || !reflect.DeepEqual(d.bm, p.Target.BareMetal.Disks) || len(d.disks) != len(p.Disks) {
		t.Fatalf("discard was given %+v", d)
	}
}

// A discard that fails is a warning: what it clears holds no guest data, and the copy and the move go on.
func TestBareMetalDiscardFailureIsAWarningNotAFailure(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.discardErr = errors.New("BLKDISCARD: operation not supported")
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("%v (%+v)", err, rec.Outcome)
	}
	if !strings.Contains(strings.Join(rec.Warnings, "\n"), "operation not supported") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

// #422: a server that stops answering while the conversion's first read is stuck on its drive fails the step, so the
// failure handling runs; the conversion is not left running until someone cancels.
func TestBareMetalServerLostDuringTheConversionFailsTheStep(t *testing.T) {
	w, e := newBMWorld(t)
	w.bw.chooseRootHangs = true
	w.bw.drivesErr = worker.ErrServerUnreachable
	done := make(chan struct{})
	var rec store.Record
	var err error
	go func() {
		defer close(done)
		rec, err = e.Move(context.Background(), bmTestPlan(), Options{})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the move is still running")
	}
	if help.CodeOf(err) != "bm-server-lost-converting" || rec.Outcome.FailedStep != "8-bm-convert" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if len(w.bm.serverNames()) != 0 {
		t.Fatalf("servers %v", w.bm.serverNames())
	}
}

// #422: a step that fails with its own error before the check's time is up, because the server's loss broke its read,
// still says the server was lost when the server does not answer.
func TestBareMetalAConversionErrorOnALostServerIsReportedAsTheLoss(t *testing.T) {
	w, e := newBMWorld(t)
	w.fail["WriteHead"] = errors.New("the inspector found no operating system on the disks")
	w.bw.drivesErr = worker.ErrServerUnreachable
	rec, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if help.CodeOf(err) != "bm-server-lost-converting" || rec.Outcome.FailedStep != "8-bm-convert" {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if !strings.Contains(err.Error(), "no operating system") {
		t.Errorf("the step's own error is lost: %v", err)
	}
}

// A conversion that fails on a server that answers keeps its own error.
func TestBareMetalAConversionErrorOnAServerThatAnswersKeepsItsError(t *testing.T) {
	w, e := newBMWorld(t)
	w.fail["WriteHead"] = errors.New("the inspector found no operating system on the disks")
	_, err := e.Move(context.Background(), bmTestPlan(), Options{})
	if err == nil || help.CodeOf(err) == "bm-server-lost-converting" {
		t.Fatalf("err %v", err)
	}
}

// A conversion on a server that still answers is not cut short by the check.
func TestBareMetalConversionWithTheServerUpIsNotCutShort(t *testing.T) {
	w, e := newBMWorld(t)
	if _, err := e.Move(context.Background(), bmTestPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	if w.count("StartInPlace") != 1 {
		t.Fatalf("conversion ran %d times", w.count("StartInPlace"))
	}
}
