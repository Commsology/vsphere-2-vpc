package classiccopy

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeRun struct {
	calls   []string
	failOn  string
	missing map[string]bool
}

func (f *fakeRun) run(name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if name == "losetup" && len(args) > 0 && args[0] == "--read-only" {
		return "/dev/loop3\n", nil
	}
	if name == f.failOn {
		return "", errors.New(name + " exited 4: directory corrupted")
	}
	return "", nil
}

func (f *fakeRun) look(name string) (string, error) {
	if f.missing[name] {
		return "", errors.New(name + ": not found in $PATH")
	}
	return "/sbin/" + name, nil
}

func TestExecFsckChecksARegionThroughAReadOnlyLoopAndAlwaysDetaches(t *testing.T) {
	f := &fakeRun{}
	c := &ExecFsck{Run: f.run, Look: f.look}
	if err := c.Check("/dev/vdb", 1048576, 8388608); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"losetup --read-only --find --show --offset 1048576 --sizelimit 8388608 /dev/vdb",
		"e2fsck -fn /dev/loop3",
		"losetup -d /dev/loop3",
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("got %v want %v", f.calls, want)
	}
	f = &fakeRun{failOn: "e2fsck"}
	c = &ExecFsck{Run: f.run, Look: f.look}
	err := c.Check("/dev/vdb", 0, 4096)
	if err == nil || !strings.Contains(err.Error(), "directory corrupted") {
		t.Fatalf("a failing e2fsck gave %v", err)
	}
	if last := f.calls[len(f.calls)-1]; last != "losetup -d /dev/loop3" {
		t.Errorf("the loop was not detached: %v", f.calls)
	}
}

func TestExecFsckSaysWhichToolIsMissing(t *testing.T) {
	c := &ExecFsck{Run: (&fakeRun{}).run, Look: (&fakeRun{missing: map[string]bool{"e2fsck": true}}).look}
	if err := c.Available(); err == nil || !strings.Contains(err.Error(), "e2fsck") {
		t.Errorf("%v", err)
	}
	c = &ExecFsck{Run: (&fakeRun{}).run, Look: (&fakeRun{missing: map[string]bool{"losetup": true}}).look}
	if err := c.Available(); err == nil || !strings.Contains(err.Error(), "losetup") {
		t.Errorf("%v", err)
	}
	c = &ExecFsck{Run: (&fakeRun{}).run, Look: (&fakeRun{}).look}
	if err := c.Available(); err != nil {
		t.Errorf("%v", err)
	}
}
