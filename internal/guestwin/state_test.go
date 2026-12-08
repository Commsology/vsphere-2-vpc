package guestwin

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestStampsRoundTripThroughTheState(t *testing.T) {
	c := newCore()
	c.Apply(write(1, 0, 3*blk, 2*blk))
	c.Cut(10)
	c.Apply(write(11, 3, 0, 512))
	c.Finish(10)
	c.MarkUntrusted(1)
	st := c.Export()

	d := newCore()
	if mismatch := d.Restore(st); mismatch {
		t.Fatal("same disks reported as a mismatch")
	}
	if !reflect.DeepEqual(d.stamps, c.stamps) || d.Generation() != c.Generation() || !d.Untrusted(1) || d.Untrusted(0) {
		t.Fatalf("restored %v gen %d", d.stamps, d.Generation())
	}
	d.Apply(write(5, 0, 0, 512)) // older than the finished cut: late
	if d.Late() != 1 {
		t.Fatal("the finished cut was not restored")
	}
}

func TestStampsAreRunLengthEncodedSoAMostlyUnwrittenDiskIsSmall(t *testing.T) {
	c := NewCore([]DiskInfo{{Number: 0, Size: 16 << 40}}) // 16 TiB, 256 Mi blocks
	c.Apply(write(1, 0, 100*blk, blk))
	if n := len(c.Export().Disks[0].Stamps); n > 3 {
		t.Fatalf("%d runs for one written block", n)
	}
}

func TestADiskThatChangedSizeStartsAgainAndIsReported(t *testing.T) {
	c := newCore()
	c.Apply(write(1, 0, 0, 512))
	st := c.Export()
	d := NewCore([]DiskInfo{{Number: 0, Size: 20 * blk}, {Number: 3, Size: 4 * blk}})
	if !d.Restore(st) {
		t.Fatal("a resized disk must be reported")
	}
	if len(d.Changed(0, 0, d.Generation())) != 0 || len(d.stamps[0]) != 20 {
		t.Fatal("the resized disk kept old stamps")
	}
}

func TestAStateWithMoreOrFewerDisksIsAMismatch(t *testing.T) {
	st := newCore().Export()
	if !NewCore([]DiskInfo{{Number: 0, Size: 10 * blk}}).Restore(st) {
		t.Fatal("a removed disk must be reported")
	}
}

func TestStateIsWrittenAtomicallyAndLoaded(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := LoadState(dir); ok || err != nil {
		t.Fatalf("no file: %v %v", ok, err)
	}
	st := State{Gen: 7, Position: Position{File: "v2v-etw-000002.etl", Events: 5}, Baseline: Losses{Events: 1}, Lost: true}
	if err := SaveState(dir, st); err != nil {
		t.Fatal(err)
	}
	got, ok, err := LoadState(dir)
	if err != nil || !ok || !reflect.DeepEqual(got, st) {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("a temporary file was left: %v", entries)
	}
}

func TestACorruptStateIsAnError(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, StateFile), []byte("{"), 0o600)
	if _, _, err := LoadState(dir); err == nil {
		t.Fatal("want an error")
	}
}
