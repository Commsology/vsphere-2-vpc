package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

const (
	rootKey = "correct horse battery staple"
	dataKey = "tr0ub4dor&3-data"
)

// keyedPlan is testPlan with a key for every encrypted volume.
func keyedPlan() plan.Plan {
	p := testPlan()
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_ROOT"}}
	return p
}

// keyReads is a fake ReadKeys: it counts the reads and returns a filter that hides the values.
type keyReads struct {
	mu    sync.Mutex
	n     int
	keys  []worker.KeyFile
	err   error
	plans []plan.Plan
}

func (k *keyReads) read(p plan.Plan) ([]worker.KeyFile, func(func(string) string) func(string) string, error) {
	k.mu.Lock()
	k.n++
	k.plans = append(k.plans, p)
	keys, err := k.keys, k.err
	k.mu.Unlock()
	filter := func(base func(string) string) func(string) string {
		return func(text string) string {
			if base != nil {
				text = base(text)
			}
			for _, kf := range keys {
				text = strings.ReplaceAll(text, kf.Value, "****")
			}
			return text
		}
	}
	return keys, filter, err
}

func withKeys(e *Engine, keys ...worker.KeyFile) *keyReads {
	k := &keyReads{keys: keys}
	e.d.ReadKeys = k.read
	return k
}

func (f *fakeWorker) onWorker() []worker.KeyFile {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]worker.KeyFile(nil), f.keysOnWorker...)
}

func TestColdUploadsTheKeysBeforeTheConversionAndRemovesThemWhenTheStepEnds(t *testing.T) {
	w, e := newWorld(t)
	k := withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	rec, err := e.Move(context.Background(), keyedPlan(), Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	if k.n != 1 {
		t.Errorf("the keys are read once at move start, not %d times", k.n)
	}
	for _, pair := range [][2]string{{"UploadKeys", "StartInPlace"}, {"UploadKeys", "InspectGuest"}, {"FixGuest", "RemoveKeys"}, {"RemoveKeys", "Flush"}, {"RemoveKeys", "DetachVolume"}} {
		mustBefore(t, w, pair[0], pair[1])
	}
	if len(w.worker.keyUploads) != 1 || w.worker.keyUploads[0][0].Value != rootKey {
		t.Errorf("uploads: %+v", w.worker.keyUploads)
	}
	if got := w.worker.onWorker(); len(got) != 0 {
		t.Errorf("keys left on the worker: %+v", got)
	}
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
}

func TestColdPlanWithoutKeysNeverTouchesTheKeyFolder(t *testing.T) {
	w, e := newWorld(t)
	k := withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	if _, err := e.Move(context.Background(), testPlan(), Options{}); err != nil {
		t.Fatal(err)
	}
	if k.n != 0 || w.count("UploadKeys") != 0 || w.count("RemoveKeys") != 0 {
		t.Errorf("a plan with no diskKeys reads, uploads and removes nothing: reads %d, calls %v", k.n, w.calls)
	}
}

func TestColdRemovesTheKeysWhenTheConversionFails(t *testing.T) {
	w, e := newWorld(t)
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	w.worker.convStatus = []worker.ConvertStatus{{Done: true, ExitCode: 1, Tail: "virt-v2v-in-place: error"}}
	rec, err := e.Move(context.Background(), keyedPlan(), Options{})
	if err == nil || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("UploadKeys") != 1 || w.count("RemoveKeys") != 1 {
		t.Errorf("one upload and one removal expected: %v", w.calls)
	}
	if got := w.worker.onWorker(); len(got) != 0 {
		t.Errorf("keys left on the worker after a failure: %+v", got)
	}
}

func TestColdRemovesTheKeysWhenTheMoveIsCancelledDuringTheConversion(t *testing.T) {
	w, e := newWorld(t)
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	ctx, cancel := context.WithCancel(context.Background())
	w.worker.convStatus = []worker.ConvertStatus{{}}
	go func() {
		for w.count("InPlaceStatus") < 2 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	_, _ = e.Move(ctx, keyedPlan(), Options{})
	if got := w.worker.onWorker(); len(got) != 0 {
		t.Errorf("keys left on the worker after a cancel: %+v", got)
	}
	if w.count("RemoveKeys") == 0 {
		t.Errorf("no removal: %v", w.calls)
	}
}

func TestAKeyThatCouldNotBeRemovedInTheStepIsRemovedAtTidyUp(t *testing.T) {
	w, e := newWorld(t)
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	w.fail["RemoveKeys"] = errors.New("exit 255: ssh dropped")
	rec, err := e.Move(context.Background(), keyedPlan(), Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	if w.count("RemoveKeys") != 2 {
		t.Errorf("the finish step tries again: %v", w.calls)
	}
	if got := w.worker.onWorker(); len(got) != 0 {
		t.Errorf("keys left: %+v", got)
	}
	found := false
	for _, x := range rec.Warnings {
		found = found || strings.Contains(x, "disk keys")
	}
	if !found {
		t.Errorf("the first failure is a warning: %v", rec.Warnings)
	}
}

func TestResumeInTheConvertStepReadsAndUploadsTheKeysAgain(t *testing.T) {
	w, e := newWorld(t)
	k := withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	p := keyedPlan()
	id := crashedAtWith(t, w, e, p, stepConvert)
	rec, _ := w.st.LoadRecord(id)
	rec.ConvertStarted = true
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	rec, err := e.Resume(context.Background(), id, Options{})
	if err != nil {
		t.Fatalf("resume: %v\ncalls: %v", err, w.calls)
	}
	if k.n != 1 || w.count("UploadKeys") != 1 {
		t.Errorf("reads %d uploads %d", k.n, w.count("UploadKeys"))
	}
	if w.count("StartInPlace") != 0 {
		t.Error("the running conversion must not be started again")
	}
	mustBefore(t, w, "UploadKeys", "InspectGuest")
	if got := w.worker.onWorker(); len(got) != 0 || rec.Outcome.Status != store.StatusSucceeded {
		t.Errorf("left %+v, outcome %+v", got, rec.Outcome)
	}
}

// idAsKey makes the move's own id the secret, so any log line that mentions the move shows whether the filter was in
// place when it was written.
func idAsKey(e *Engine, id string) *keyReads {
	return withKeys(e, worker.KeyFile{Device: "all", Value: id})
}

func logLines() (func(string), func() string) {
	var mu sync.Mutex
	var lines []string
	return func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() },
		func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(lines, "\n") }
}

func TestResumePastTheConversionLoadsTheKeysAndStillFinishesWhenOneCannotBeRead(t *testing.T) {
	w, e := newWorld(t)
	k := withKeys(e, worker.KeyFile{Device: "all", Value: "rs1"})
	k.err = help.Errorf("disk-key-unavailable", "all")
	id := crashedAtWith(t, w, e, keyedPlan(), stepConfirm)
	log, text := logLines()
	if _, err := e.Resume(context.Background(), id, Options{Log: log}); err != nil {
		t.Fatalf("a move past the conversion resumes without its keys: %v", err)
	}
	if k.n != 1 {
		t.Errorf("keys read %d times", k.n)
	}
	if strings.Contains(text(), "rs1") || !strings.Contains(text(), "****") {
		t.Errorf("the values read before the failure must be hidden:\n%s", text())
	}
}

func TestResumeInTheConvertStepFailsWhenItsKeyCannotBeRead(t *testing.T) {
	w, e := newWorld(t)
	k := withKeys(e)
	k.err = help.Errorf("disk-key-unavailable", "all")
	id := crashedAtWith(t, w, e, keyedPlan(), stepConvert)
	rec, err := e.Resume(context.Background(), id, Options{})
	if help.CodeOf(err) != "disk-key-unavailable" || rec.Outcome.Status != store.StatusFellBack {
		t.Fatalf("err %v outcome %+v", err, rec.Outcome)
	}
	if w.count("StartInPlace") != 0 || w.count("UploadKeys") != 0 {
		t.Errorf("no conversion without the key: %v", w.calls)
	}
}

func TestResumedMoveHidesKeysInTheLogsItKeeps(t *testing.T) {
	w, e := newWorld(t)
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	id := crashedAtWith(t, w, e, keyedPlan(), stepConvert)
	w.worker.convLog = "opened with " + rootKey
	rec, _ := w.st.LoadRecord(id)
	rec.ConvertStarted = true
	if err := w.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Resume(context.Background(), id, Options{}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	path, _ := w.st.LogPath(id, "convert.log")
	kept, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(kept), rootKey) || !strings.Contains(string(kept), "****") {
		t.Errorf("kept log %q %v", kept, err)
	}
}

func TestResumeRemovesAKeyFolderTheCrashedProcessLeft(t *testing.T) {
	w, e := newWorld(t)
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	id := crashedAtWith(t, w, e, keyedPlan(), stepCopy)
	w.worker.keysOnWorker = []worker.KeyFile{{Device: "all", Value: rootKey}}
	if _, err := e.Resume(context.Background(), id, Options{}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if w.count("RemoveKeys") == 0 || len(w.worker.onWorker()) != 0 {
		t.Errorf("the leftover keys must be removed: %v", w.calls)
	}
}

func TestResumeInTheConvertStepClearsTheFolderBeforeItUploadsFreshKeys(t *testing.T) {
	w, e := newWorld(t)
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	id := crashedAtWith(t, w, e, keyedPlan(), stepConvert)
	if _, err := e.Resume(context.Background(), id, Options{}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	mustBefore(t, w, "RemoveKeys", "UploadKeys")
}

func TestWarmResumeAtItsConvertStepLoadsKeysAndHidesThemFromTheFirstLine(t *testing.T) {
	ww := newWarmWorld(t)
	crashWarmAt(t, ww, "StartInPlace")
	rec, _ := ww.st.LoadRecord(warmID)
	rec.Plan.Guest.DiskKeys = keyedPlan().Guest.DiskKeys
	if err := ww.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	k := idAsKey(ww.e, warmID)
	log, text := logLines()
	_, _ = ww.e.Resume(withDeadline(t), warmID, Options{Log: log})
	if k.n != 1 {
		t.Errorf("keys read %d times", k.n)
	}
	if strings.Contains(text(), warmID) || !strings.Contains(text(), "****") {
		t.Errorf("the filter must be in place before the first line:\n%s", text())
	}
}

func TestVeeamResumeAtCopyConvertLoadsKeysAndHidesThemFromTheFirstLine(t *testing.T) {
	w, e, r := veeamRecordStopped(t, "vk1", stepRAttach)
	r.mu.Lock()
	r.rec.Plan.Guest.DiskKeys = keyedPlan().Guest.DiskKeys
	r.mu.Unlock()
	setStep(r, stepCopyConvert)
	k := idAsKey(e, "vk1")
	log, text := logLines()
	_, _ = e.Resume(context.Background(), "vk1", Options{Log: log})
	if k.n != 1 {
		t.Errorf("keys read %d times", k.n)
	}
	if strings.Contains(text(), "vk1") || !strings.Contains(text(), "****") {
		t.Errorf("the filter must be in place before the first line:\n%s", text())
	}
	_ = w
}

func TestAKeyThatCannotBeReadStopsTheMoveBeforeAnyResourceExists(t *testing.T) {
	w, e := newWorld(t)
	k := withKeys(e)
	k.err = help.Errorf("disk-key-unavailable", "all")
	rec, err := e.Move(context.Background(), keyedPlan(), Options{})
	if help.CodeOf(err) != "disk-key-unavailable" || rec.Outcome.ErrorCode != "disk-key-unavailable" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if rec.Outcome.FailedStep != stepPlan || w.count("CreateKey") != 0 || w.count("CreateWorker") != 0 {
		t.Errorf("step %q, calls %v", rec.Outcome.FailedStep, w.calls)
	}
}

func TestAPlanWithKeysAndNoKeyReaderIsRefused(t *testing.T) {
	_, e := newWorld(t)
	rec, err := e.Move(context.Background(), keyedPlan(), Options{})
	if help.CodeOf(err) != "disk-key-unavailable" || rec.Outcome.Status != store.StatusFailed {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
}

func TestWarmUploadsTheKeysInItsConvertStep(t *testing.T) {
	ww := newWarmWorld(t)
	k := withKeys(ww.e, worker.KeyFile{Device: "all", Value: rootKey})
	p := warmPlan()
	p.Guest.DiskKeys = keyedPlan().Guest.DiskKeys
	ww.request(t, "switchover")
	rec, err := ww.run(t, p, Options{})
	if err != nil {
		t.Fatalf("warm move: %v\ncalls: %v", err, ww.calls)
	}
	if k.n != 1 || ww.exactly("UploadKeys") != 1 || ww.exactly("RemoveKeys") < 1 {
		t.Errorf("reads %d, calls %v", k.n, ww.calls)
	}
	mustBefore(t, ww.world, "UploadKeys", "StartInPlace")
	mustBefore(t, ww.world, "FixGuest", "RemoveKeys")
	if got := ww.worker.onWorker(); len(got) != 0 || rec.Outcome.Status != store.StatusSucceeded {
		t.Errorf("left %+v, outcome %+v", got, rec.Outcome)
	}
}

func TestVeeamUploadsTheKeysBeforeTheInspectionAndRemovesThemAfterTheFixes(t *testing.T) {
	p := veeamPlan()
	p.Guest.DiskKeys = keyedPlan().Guest.DiskKeys
	w, e := newVeeamWorld(t, p)
	k := withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	if k.n != 1 {
		t.Errorf("reads %d", k.n)
	}
	for _, pair := range [][2]string{{"UploadKeys", "InspectGuest"}, {"UploadKeys", "FixGuest"}, {"FixGuest", "RemoveKeys"}} {
		mustBefore(t, w.world, pair[0], pair[1])
	}
	if got := w.worker.onWorker(); len(got) != 0 || rec.Outcome.Status != store.StatusSucceeded {
		t.Errorf("left %+v, outcome %+v", got, rec.Outcome)
	}
}

func TestVeeamEncryptedRootWithNoKeyFailsBeforeTheConversionStarts(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.worker.bootEnc = "crypto_LUKS"
	rec, err := e.Move(context.Background(), p, Options{})
	if help.CodeOf(err) != "guest-disk-encrypted-no-key" || rec.Outcome.FailedStep != stepCopyConvert {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
	if w.count("StartConvert") != 0 {
		t.Errorf("the conversion must not start: %v", w.calls)
	}
}

func TestColdEncryptedRootWithNoKeyFailsAndNamesTheDeviceAndTheFlag(t *testing.T) {
	w, e := newWorld(t)
	w.worker.bootEnc = "crypto_LUKS"
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if help.CodeOf(err) != "guest-disk-encrypted-no-key" {
		t.Fatalf("err %v", err)
	}
	for _, want := range []string{"/dev/sda2", "--disk-key", "LUKS", "root"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q: %v", want, err)
		}
	}
	if rec.Outcome.Status != store.StatusFellBack || rec.Outcome.FailedStep != stepConvert || rec.Outcome.ErrorCode != "guest-disk-encrypted-no-key" {
		t.Errorf("outcome %+v", rec.Outcome)
	}
	if w.count("StartInPlace") != 0 || w.count("UploadKeys") != 0 || w.count("FixGuest") != 0 {
		t.Errorf("nothing may run on an encrypted root with no key: %v", w.calls)
	}
}

func TestColdEncryptedBitLockerRootWithNoKeyFailsToo(t *testing.T) {
	w, e := newWorld(t)
	w.worker.bootEnc = "BitLocker"
	_, err := e.Move(context.Background(), testPlan(), Options{})
	if help.CodeOf(err) != "guest-disk-encrypted-no-key" || !strings.Contains(err.Error(), "BitLocker") {
		t.Fatalf("err %v", err)
	}
}

func TestColdEncryptedDataDiskWithNoKeyIsCopiedAndNoted(t *testing.T) {
	w, e := newWorld(t)
	w.worker.dataEnc = "crypto_LUKS"
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	found := false
	for _, n := range rec.Notes {
		found = found || strings.Contains(n, "data") && strings.Contains(n, "encrypted") && strings.Contains(n, "copied as it is")
	}
	if !found {
		t.Errorf("notes: %v", rec.Notes)
	}
	if rec.Outcome.Status != store.StatusSucceeded || w.count("StartInPlace") != 1 {
		t.Errorf("outcome %+v", rec.Outcome)
	}
}

func TestColdKeyForAnotherDeviceDoesNotCoverTheEncryptedRoot(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "/dev/sdb2", From: "env:V2V_DISK_KEY_DATA"}}
	withKeys(e, worker.KeyFile{Device: "/dev/sdb2", Value: dataKey})
	w.worker.bootEnc = "crypto_LUKS"
	_, err := e.Move(context.Background(), p, Options{})
	if help.CodeOf(err) != "guest-disk-encrypted-no-key" {
		t.Fatalf("err %v", err)
	}
}

func TestColdKeyNamingTheRootVolumeCoversIt(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "/dev/sda2", From: "env:V2V_DISK_KEY_ROOT"}, {Device: "/dev/sdb2", From: "env:V2V_DISK_KEY_DATA"}}
	withKeys(e, worker.KeyFile{Device: "/dev/sda2", Value: rootKey}, worker.KeyFile{Device: "/dev/sdb2", Value: dataKey})
	w.worker.bootEnc, w.worker.dataEnc = "crypto_LUKS", "BitLocker"
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil {
		t.Fatalf("move: %v\ncalls: %v", err, w.calls)
	}
	for _, n := range rec.Notes {
		if strings.Contains(n, "copied as it is") {
			t.Errorf("a data disk with a key is not copied as it is: %q", n)
		}
	}
	if len(w.worker.keyUploads) != 1 || len(w.worker.keyUploads[0]) != 2 {
		t.Errorf("uploads %+v", w.worker.keyUploads)
	}
}

func TestAKeyValueIsHiddenInTheLogTheRecordAndTheKeptLogs(t *testing.T) {
	w, e := newWorld(t)
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	w.worker.convLog = "virt-v2v: opening with " + rootKey + "\n"
	w.worker.convStatus = []worker.ConvertStatus{{Done: true, ExitCode: 1, Tail: "cannot open: " + rootKey}}
	w.worker.fixMsgs = nil
	var lines []string
	var mu sync.Mutex
	rec, err := e.Move(context.Background(), keyedPlan(), Options{Log: func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() }})
	if err == nil {
		t.Fatal("the conversion was made to fail")
	}
	mu.Lock()
	all := strings.Join(lines, "\n")
	mu.Unlock()
	if strings.Contains(all, rootKey) {
		t.Errorf("the log holds the key:\n%s", all)
	}
	if !strings.Contains(all, "****") {
		t.Errorf("the failure line should show the redaction:\n%s", all)
	}
	raw, _ := json.Marshal(rec)
	if strings.Contains(string(raw), rootKey) {
		t.Errorf("the record holds the key: %s", raw)
	}
	if strings.Contains(err.Error(), rootKey) {
		t.Errorf("the error returned to the caller holds the key: %v", err)
	}
	path, _ := w.st.LogPath(rec.ID, "convert.log")
	kept, lerr := os.ReadFile(path)
	if lerr != nil || strings.Contains(string(kept), rootKey) || !strings.Contains(string(kept), "****") {
		t.Errorf("kept conversion log: %q %v", kept, lerr)
	}
}

func TestTheKeysAreReadBeforeTheFirstLogLine(t *testing.T) {
	_, e := newWorld(t)
	k := withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	readsAtFirstLine := -1
	_, _ = e.Move(context.Background(), keyedPlan(), Options{Log: func(l string) {
		if readsAtFirstLine < 0 {
			k.mu.Lock()
			readsAtFirstLine = k.n
			k.mu.Unlock()
		}
	}})
	if readsAtFirstLine != 1 {
		t.Errorf("the keys were read %d times before the first line was logged; the filter must be in place by then", readsAtFirstLine)
	}
}

// #293: the cryptsetup of a worker started from the stock Ubuntu 24.04 image (2.7.0) cannot unlock a BitLocker volume
// whose protection is suspended, so the move says so before the conversion starts, and names both ways out.
func TestColdSuspendedBitLockerRootWithAKeyFailsBeforeTheConversionOnAnOldWorker(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_BL", Kind: "bitlocker"}}
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	w.worker.bootEnc, w.worker.suspended, w.worker.cryptsetup = "BitLocker", true, "2.7.0"
	rec, err := e.Move(context.Background(), p, Options{})
	if help.CodeOf(err) != "bitlocker-suspended" {
		t.Fatalf("err %v", err)
	}
	for _, want := range []string{"/dev/sda2", "manage-bde -protectors -enable", "2.7.0", "2.8.4", "V2V_WORKER_IMAGE", "built before", "--name-prefix"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q: %v", want, err)
		}
	}
	if rec.Outcome.ErrorCode != "bitlocker-suspended" || w.count("StartInPlace") != 0 || rec.BitLockerClearKey {
		t.Errorf("outcome %+v, calls %v", rec.Outcome, w.calls)
	}
}

func TestColdSuspendedBitLockerRootWithNoKeyFailsOnAnOldWorker(t *testing.T) {
	w, e := newWorld(t)
	w.worker.bootEnc, w.worker.suspended = "BitLocker", true // a version the worker could not read counts as too old
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if help.CodeOf(err) != "bitlocker-suspended" || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("err %v", err)
	}
	if w.count("StartInPlace") != 0 || w.count("UploadKeys") != 0 || rec.BitLockerClearKey {
		t.Errorf("calls %v", w.calls)
	}
}

// #299: a worker whose cryptsetup opens a clear key converts a suspended volume. With a key in the plan the key is
// given as before (cryptsetup tries the clear key first, so the key does not matter).
func TestColdSuspendedBitLockerRootOpensWithTheClearKey(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_BL", Kind: "bitlocker"}}
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	w.worker.bootEnc, w.worker.suspended, w.worker.cryptsetup = "BitLocker", true, "2.8.9"
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || w.count("StartInPlace") != 1 {
		t.Fatalf("err %v, outcome %+v, calls %v", err, rec.Outcome, w.calls)
	}
	if !rec.BitLockerClearKey {
		t.Error("the record does not say the volume was opened with its clear key")
	}
	if len(w.worker.keyUploads) == 0 || len(w.worker.keyUploads[0]) != 1 || w.worker.keyUploads[0][0].Device != "all" {
		t.Errorf("uploads %+v: the plan's key covers the volume, so nothing is added", w.worker.keyUploads)
	}
	if notes := strings.Join(rec.Notes, "|"); !strings.Contains(notes, "/dev/sda2") || !strings.Contains(notes, "clear key") {
		t.Errorf("notes: %s", notes)
	}
}

// #299: with no key in the plan, the libguestfs tools would ask for one at a terminal the worker does not have, so the
// volume is given a stand-in key that is not secret; cryptsetup opens the clear key without reading it.
func TestColdSuspendedBitLockerRootWithNoKeyOpensWithTheClearKey(t *testing.T) {
	w, e := newWorld(t)
	w.worker.bootEnc, w.worker.dataEnc, w.worker.suspended, w.worker.cryptsetup = "BitLocker", "BitLocker", true, "2.8.9"
	rec, err := e.Move(context.Background(), testPlan(), Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || w.count("StartInPlace") != 1 {
		t.Fatalf("err %v, outcome %+v, calls %v", err, rec.Outcome, w.calls)
	}
	want := []worker.KeyFile{{Device: "/dev/sda2", Value: clearKeyStandIn}, {Device: "/dev/sdb2", Value: clearKeyStandIn}}
	if len(w.worker.keyUploads) != 1 || !reflect.DeepEqual(w.worker.keyUploads[0], want) {
		t.Errorf("uploads %+v, want %+v", w.worker.keyUploads, want)
	}
	if len(w.worker.keysOnWorker) != 0 {
		t.Errorf("the stand-in keys were left on the worker: %+v", w.worker.keysOnWorker)
	}
	if notes := strings.Join(rec.Notes, "|"); strings.Contains(notes, "copied as it is") {
		t.Errorf("a data disk that opens is not copied as it is: %s", notes)
	}
	if !rec.BitLockerClearKey {
		t.Error("the record does not say the volume was opened with its clear key")
	}
}

// The check runs again when a move resumes at the convert step; the stand-in keys are not given twice.
func TestCheckEncryptedGivesEachStandInKeyOnce(t *testing.T) {
	w, e := newWorld(t)
	w.worker.bootEnc, w.worker.suspended, w.worker.cryptsetup = "BitLocker", true, "2.8.9"
	r := &run{e: e, ctx: context.Background(), rec: store.Record{}}
	p := testPlan()
	devs := []string{"vdb", "vdc"}
	for i := 0; i < 2; i++ {
		if err := r.checkEncrypted(w.worker, p, devs); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.standIns) != 1 {
		t.Errorf("stand-in keys %+v, want one", r.standIns)
	}
}

func TestColdBitLockerRootWithProtectionOnConvertsAsBefore(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Guest.DiskKeys = []plan.DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_BL", Kind: "bitlocker"}}
	withKeys(e, worker.KeyFile{Device: "all", Value: rootKey})
	w.worker.bootEnc = "BitLocker"
	rec, err := e.Move(context.Background(), p, Options{})
	if err != nil || rec.Outcome.Status != store.StatusSucceeded || w.count("StartInPlace") != 1 {
		t.Fatalf("err %v, outcome %+v", err, rec.Outcome)
	}
}
