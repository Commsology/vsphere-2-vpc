package classiccopy

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

func TestListWritesTheExtentsAndTheCountsForABootDisk(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	d, _ := ext4Disk(t, goodCfg())
	if err := os.WriteFile(src, d.b, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "list")
	r, err := List(src, true, out, &fakeFsck{}, func(string) {})
	if err != nil || r.Whole {
		t.Fatalf("%+v %v", r, err)
	}
	got, err := ReadExtents(out)
	if err != nil || len(got) == 0 {
		t.Fatalf("%v %v", got, err)
	}
	// a boot disk under the stock image's size is written whole: the extents are copied and the gaps are zeroed, and the
	// report says how much of each
	var listed uint64
	for _, e := range got {
		listed += e.Length
	}
	if r.Total != 12*mib || r.Report.WillWrite != 12*mib || r.Report.WillCopy != listed || r.Report.WillZero != 12*mib-listed || listed >= 12*mib {
		t.Errorf("total %d, report %+v, listed %d", r.Total, r.Report, listed)
	}
	// the same disk as a data disk writes only what is listed
	r, err = List(src, false, out, &fakeFsck{}, func(string) {})
	if err != nil || r.Total != listed || r.Report.WillWrite != listed || r.Report.WillZero != 0 || r.Report.WillCopy != listed {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := List(filepath.Join(dir, "none"), false, out, &fakeFsck{}, func(string) {}); err == nil {
		t.Error("a source that is not there was listed")
	} else {
		var re *ReadError
		if !errors.As(err, &re) {
			t.Errorf("%T", err)
		}
	}
}

func TestRunCopiesTheListedExtentsAndWritesProgress(t *testing.T) {
	dir := t.TempDir()
	src, dst, list, prog := filepath.Join(dir, "src"), filepath.Join(dir, "dst"), filepath.Join(dir, "list"), filepath.Join(dir, "progress")
	if err := os.WriteFile(src, bytes.Repeat([]byte("s"), mib), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, bytes.Repeat([]byte("x"), 2*mib), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteExtents(list, []guestcopy.Extent{ext(64<<10, 64<<10)}); err != nil {
		t.Fatal(err)
	}
	if err := Run(src, dst, true, list, prog, 1000, 5000, &fakeFsck{}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dst)
	if len(b) != 2*mib || b[0] != 0 || b[64<<10] != 's' || b[mib-1] != 0 || b[mib] != 'x' {
		t.Fatal("the target does not hold the listed extent, the zeroed gaps and what was already past the disk")
	}
	p, _ := os.ReadFile(prog)
	if want := "write 1049576 5000"; strings.TrimSpace(string(p)) != want {
		t.Fatalf("progress %q, want %q", p, want)
	}
	if err := Run(src, filepath.Join(dir, "no", "dst"), true, list, prog, 0, 1, &fakeFsck{}, func(string) {}); err == nil {
		t.Error("an unwritable target passed")
	} else {
		var we *WriteError
		if !errors.As(err, &we) {
			t.Errorf("%T", err)
		}
	}
}
