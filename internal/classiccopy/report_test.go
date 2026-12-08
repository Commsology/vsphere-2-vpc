package classiccopy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

func TestLineSaysWhatEachPartitionDidAndWhatTheDiskWrites(t *testing.T) {
	r := DiskReport{Source: "csrc0", Size: 8 * mib, WillWrite: 3 * mib, Wrote: 3 * mib, Seconds: 12, Copied: true, Parts: []PartReport{
		{Start: mib, Length: 3 * mib, FS: "ext4", Listed: 100, Used: 120, HasUsed: true, Checked: true},
		{Start: 4 * mib, Length: 4 * mib, FS: "xfs", Whole: true, Reason: "xfs: read whole"},
		{Start: 9 * mib, Length: mib, Whole: true, Reason: "unsupported type"},
	}}
	want := "disk app: ext4 partition at byte 1048576: listed 100 of 120 used bytes, fsck of the copy clean; " +
		"xfs partition at byte 4194304: read whole: xfs: read whole; " +
		"partition at byte 9437184: read whole: unsupported type; " +
		"will write 3145728 bytes of 8388608; wrote 3145728 bytes in 12 seconds"
	if got := r.Line("app"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	r = DiskReport{Source: "csrc0", Size: 8 * mib, WillWrite: 8 * mib, Whole: true, Reason: "the disk has no partition table"}
	want = "disk app: read whole: the disk has no partition table; will write 8388608 bytes of 8388608"
	if got := r.Line("app"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestLineSplitsTheBytesCopiedFromTheBytesZeroed(t *testing.T) {
	r := DiskReport{Source: "csrc0", Size: 8 * mib, WillWrite: 8 * mib, WillCopy: 3 * mib, WillZero: 5 * mib,
		Wrote: 8 * mib, WroteZero: 5 * mib, Seconds: 2, Copied: true}
	want := "disk app: will write 8388608 bytes of 8388608 (3145728 copied from the source, 5242880 zeroed); " +
		"wrote 8388608 bytes (3145728 copied, 5242880 zeroed) in 2 seconds"
	if got := r.Line("app"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestListWritesTheReportBesideTheExtentsAndRunCompletesIt(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	d, _ := ext4Disk(t, goodCfg())
	if err := os.WriteFile(src, d.b, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "list")
	l, err := List(src, false, out, &fakeFsck{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if l.Report.WillWrite != l.Total || l.Report.Size != 12*mib || l.Report.Source != "src" {
		t.Fatalf("%+v", l.Report)
	}
	rep, err := ReadReport(out + ReportSuffix)
	if err != nil || !reflect.DeepEqual(rep, l.Report) {
		t.Fatalf("%v: %+v vs %+v", err, rep, l.Report)
	}
	if strings.Contains(string(mustRead(t, out+ReportSuffix)), "\n\n") || strings.Count(string(mustRead(t, out+ReportSuffix)), "\n") != 1 {
		t.Error("the report must be one line of JSON")
	}
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(dst, make([]byte, 12*mib), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeFsck{}
	if err := Run(src, dst, false, out, filepath.Join(dir, "progress"), 0, l.Total, f, func(string) {}); err != nil {
		t.Fatal(err)
	}
	rep, err = ReadReport(out + ReportSuffix)
	if err != nil || !rep.Copied || rep.Wrote != l.Total || rep.WillWrite != l.Total || rep.WroteZero != 0 {
		t.Fatalf("%v %+v", err, rep)
	}
	if want := []string{"check " + dst + " 1048576 8389632"}; !reflect.DeepEqual(f.calls, want) {
		t.Errorf("fsck calls %v, want %v (only the ext4 partition listed by its bitmaps is checked)", f.calls, want)
	}
	if !rep.Parts[0].Checked || rep.Parts[0].Whole {
		t.Errorf("%+v", rep.Parts[0])
	}
}

// A copy whose fsck fails is copied whole for that partition, and the report says why.
func TestRunCopiesAPartitionWholeWhenTheFsckOfTheCopyFails(t *testing.T) {
	dir := t.TempDir()
	src, dst, out := filepath.Join(dir, "src"), filepath.Join(dir, "dst"), filepath.Join(dir, "list")
	d, _ := ext4Disk(t, goodCfg())
	// a block the bitmaps call free but which holds data: a list cannot hold it, only a whole copy does
	d.b[mib+6000*1024] = 'D'
	if err := os.WriteFile(src, d.b, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := List(src, false, out, &fakeFsck{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, make([]byte, 12*mib), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeFsck{failures: []error{errors.New("e2fsck exited 4: Pass 2: directory corrupted")}}
	var log []string
	if err := Run(src, dst, false, out, filepath.Join(dir, "progress"), 0, l.Total, f, func(s string) { log = append(log, s) }); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, dst)
	if got[mib+6000*1024] != 'D' {
		t.Error("the partition was not copied whole after the fsck failed")
	}
	if !strings.Contains(strings.Join(log, "\n"), "fsck of the copy failed: e2fsck exited 4: Pass 2: directory corrupted; copied whole") {
		t.Errorf("log: %v", log)
	}
	rep, _ := ReadReport(out + ReportSuffix)
	p := rep.Parts[0]
	if !p.Whole || p.Checked || !strings.Contains(p.Reason, "fsck of the copy failed") || !strings.Contains(p.Reason, "copied whole") {
		t.Errorf("%+v", p)
	}
	if rep.Wrote != l.Total+8*mib+1024 || !rep.Copied {
		t.Errorf("Wrote %d, want the list plus the whole partition (%d)", rep.Wrote, l.Total+8*mib+1024)
	}
}

func TestRunWithNoReportFileStillCopies(t *testing.T) {
	dir := t.TempDir()
	src, dst, list := filepath.Join(dir, "src"), filepath.Join(dir, "dst"), filepath.Join(dir, "list")
	if err := os.WriteFile(src, make([]byte, mib), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, make([]byte, mib), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteExtents(list, []guestcopy.Extent{ext(0, 4096)}); err != nil {
		t.Fatal(err)
	}
	if err := Run(src, dst, false, list, filepath.Join(dir, "p"), 0, 4096, &fakeFsck{}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(list + ReportSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a report appeared from nothing: %v", err)
	}
}

func TestDiskReportSurvivesJSON(t *testing.T) {
	r := DiskReport{Source: "csrc1", Size: 5, Parts: []PartReport{{Start: 1, Length: 2, FS: "ext4", Listed: 3, Used: 4, HasUsed: true, Checked: true}}, WillWrite: 5, WillCopy: 2, WillZero: 3, WroteZero: 1}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back DiskReport
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(r, back) {
		t.Fatalf("%v %+v", err, back)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeFsck is a Fsck for tests. calls records "check <dev> <offset> <length>"; failures are returned in turn.
type fakeFsck struct {
	missing  error
	calls    []string
	failures []error
}

func (f *fakeFsck) Available() error { return f.missing }
func (f *fakeFsck) Check(dev string, offset, length uint64) error {
	f.calls = append(f.calls, fmt.Sprintf("check %s %d %d", dev, offset, length))
	if len(f.failures) > 0 {
		err := f.failures[0]
		f.failures = f.failures[1:]
		return err
	}
	return nil
}
