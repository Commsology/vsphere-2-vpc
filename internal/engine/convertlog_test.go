package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// The conversion log is copied from the worker into the move's folder before the worker is deleted, on success,
// failure and fall-back, through the secret filter. A failed copy is a warning (#63).
func readConvertLog(t *testing.T, w *world, id string) (string, error) {
	t.Helper()
	p, err := w.st.LogPath(id, "convert.log")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	return string(b), err
}

func TestConversionLogIsKeptOnSuccessBeforeTheWorkerGoes(t *testing.T) {
	w, e := newWorld(t)
	w.worker.convLog = "fstrim took 0.2s\n"
	rec := moveOK(t, w, e, testPlan())
	got, err := readConvertLog(t, w, rec.ID)
	if err != nil || got != "fstrim took 0.2s\n" {
		t.Fatalf("convert.log %q err %v", got, err)
	}
	if w.index("ConversionLog") < 0 || w.index("ConversionLog") > w.index("DeleteInstance:worker") {
		t.Fatalf("the log must be read before the worker is deleted: %v", w.calls)
	}
}

func TestConversionLogIsKeptOnFallBackAndFiltered(t *testing.T) {
	w, e := newWorld(t)
	w.worker.convLog = "password hunter2 here\n"
	w.worker.convErr = errors.New("conversion broke")
	e.d.Redact = func(s string) string { return strings.ReplaceAll(s, "hunter2", "****") }
	rec, _ := e.Move(context.Background(), testPlan(), Options{})
	got, err := readConvertLog(t, w, rec.ID)
	if err != nil || got != "password **** here\n" {
		t.Fatalf("convert.log %q err %v", got, err)
	}
}

func TestConversionLogIsKeptWhenAStepAfterTheConversionFails(t *testing.T) {
	w, e := newWorld(t)
	w.worker.convLog = "log\n"
	w.fail["DetachVolume"] = errors.New("boom")
	rec, _ := e.Move(context.Background(), testPlan(), Options{})
	if got, err := readConvertLog(t, w, rec.ID); err != nil || got != "log\n" {
		t.Fatalf("convert.log %q err %v", got, err)
	}
}

func TestAFailedLogCopyIsOnlyAWarning(t *testing.T) {
	w, e := newWorld(t)
	w.worker.convLogErr = errors.New("ssh gone")
	rec := moveOK(t, w, e, testPlan())
	if !strings.Contains(strings.Join(rec.Warnings, "|"), "ssh gone") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
}

func TestNoConversionLogIsReadBeforeTheConversionStarts(t *testing.T) {
	w, e := newWorld(t)
	w.fail["Prepare"] = errors.New("no snapshot")
	_, _ = e.Move(context.Background(), testPlan(), Options{})
	if w.count("ConversionLog") != 0 {
		t.Fatalf("no conversion ran: %v", w.calls)
	}
}

// A Veeam move reads the log of the conversion it ran, not the vSphere worker's log, and keeps it on failure (#117).
func TestAFailedVeeamConversionKeepsItsFullLogFiltered(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.restoreLog = "virt-v2v: password hunter2 rejected\n"
	w.wk.states = []worker.ConvertStatus{{Done: true, ExitCode: 1}}
	e.d.Redact = func(s string) string { return strings.ReplaceAll(s, "hunter2", "****") }
	rec, err := e.Move(context.Background(), p, Options{})
	if err == nil {
		t.Fatal("want a failure")
	}
	got, rerr := readConvertLog(t, w.world, rec.ID)
	if rerr != nil || got != "virt-v2v: password **** rejected\n" {
		t.Fatalf("convert.log %q err %v", got, rerr)
	}
	if w.count("ConversionLog") != 0 || w.count("RestoreConversionLog") != 1 {
		t.Fatalf("the Veeam worker's own log is read once: %v", w.calls)
	}
	mustBefore(t, w.world, "RestoreConversionLog", "DeleteInstance:worker")
}

func TestASucceededVeeamMoveKeepsItsConversionLogOnce(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.restoreLog = "ok\n"
	if _, err := e.Move(context.Background(), p, Options{}); err != nil {
		t.Fatal(err)
	}
	if w.count("RestoreConversionLog") != 1 {
		t.Fatalf("calls %v", w.calls)
	}
}

func TestNoVeeamConversionLogIsReadBeforeTheConversionStarts(t *testing.T) {
	p := veeamPlan()
	w, e := newVeeamWorld(t, p)
	w.wk.layout = "gpt-efi" // the boot layout check fails before the conversion
	_, _ = e.Move(context.Background(), p, Options{})
	if w.count("RestoreConversionLog") != 0 {
		t.Fatalf("no conversion ran: %v", w.calls)
	}
}
