package guestinstall

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

type fakeSystemctl struct{ calls []string }

func (f *fakeSystemctl) run(args ...string) error {
	f.calls = append(f.calls, strings.Join(args, " "))
	return nil
}

func opts(t *testing.T, sc *fakeSystemctl) Options {
	return Options{Root: t.TempDir(), Binary: []byte("per-move file"), Systemctl: sc.run, IsRoot: func() bool { return true }}
}

func walk(t *testing.T, root string) []string {
	var out []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			out = append(out, strings.TrimPrefix(p, root))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func TestInstallWritesTheServiceTheFileAndTheDataFolder(t *testing.T) {
	sc := &fakeSystemctl{}
	o := opts(t, sc)
	if _, err := Install(o); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(o.Root, BinaryPath))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("binary %v %v", st, err)
	}
	dir, err := os.Stat(filepath.Join(o.Root, DataDir))
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("data folder %v %v", dir, err)
	}
	unit, err := os.ReadFile(filepath.Join(o.Root, UnitPath))
	if err != nil || !strings.Contains(string(unit), "ExecStart="+BinaryPath+" run") || !strings.Contains(string(unit), "Restart=always") {
		t.Fatalf("unit %q %v", unit, err)
	}
	if strings.Join(sc.calls, "|") != "daemon-reload|enable --now v2v-guest.service" {
		t.Fatalf("systemctl calls %v", sc.calls)
	}
}

func TestInstallRefusesAnyoneButRoot(t *testing.T) {
	o := opts(t, &fakeSystemctl{})
	o.IsRoot = func() bool { return false }
	if _, err := Install(o); err == nil {
		t.Fatal("want an error")
	}
	if len(walk(t, o.Root)) != 0 {
		t.Fatal("a refused install left files")
	}
}

func TestUninstallRemovesEveryObjectInstallCreated(t *testing.T) {
	sc := &fakeSystemctl{}
	o := opts(t, sc)
	made, err := Install(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(made.Objects) < 3 {
		t.Fatalf("ledger %v", made.Objects)
	}
	removed, err := Uninstall(o)
	if err != nil {
		t.Fatal(err)
	}
	if left := walk(t, o.Root); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if _, err := os.Stat(filepath.Join(o.Root, DataDir)); err == nil {
		t.Fatal("data folder left behind")
	}
	if !reflect.DeepEqual(sortedPaths(removed), sortedPaths(made.Objects)) {
		t.Fatalf("removed %v, installed %v", removed, made.Objects)
	}
	if sc.calls[len(sc.calls)-1] != "daemon-reload" || !contains(sc.calls, "disable --now v2v-guest.service") {
		t.Fatalf("systemctl calls %v", sc.calls)
	}
}

func TestUninstallAlsoRemovesObjectsLaterStepsAddedToTheLedger(t *testing.T) {
	o := opts(t, &fakeSystemctl{})
	if _, err := Install(o); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(o.Root, DataDir, "state.bin")
	if err := os.WriteFile(extra, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Record(o, Object{Kind: "file", Path: extra}); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall(o); err != nil {
		t.Fatal(err)
	}
	if left := walk(t, o.Root); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if _, err := os.Stat(filepath.Join(o.Root, DataDir)); err == nil {
		t.Fatal("data folder left behind")
	}
}

func TestUninstallTwiceIsHarmless(t *testing.T) {
	o := opts(t, &fakeSystemctl{})
	if _, err := Install(o); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall(o); err != nil {
		t.Fatal(err)
	}
	removed, err := Uninstall(o)
	if err != nil || len(removed) != 0 {
		t.Fatalf("second uninstall: %v %v", removed, err)
	}
}

func sortedPaths(os []Object) []string {
	var p []string
	for _, o := range os {
		p = append(p, o.Kind+" "+o.Path)
	}
	sort.Strings(p)
	return p
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// A move whose worker was replaced gets a new per-move file. It is installed over the old one: the service restarts with the new
// settings, and what the first install and the tracker recorded is still in the ledger, so uninstall removes all of it.
func TestInstallingAgainReplacesTheFileRestartsTheServiceAndKeepsTheLedger(t *testing.T) {
	sc := &fakeSystemctl{}
	o := opts(t, sc)
	if _, err := Install(o); err != nil {
		t.Fatal(err)
	}
	pin := filepath.Join(o.Root, "sys/fs/bpf/v2v-guest")
	if err := os.MkdirAll(pin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Record(o, Object{Kind: "dir", Path: pin}); err != nil {
		t.Fatal(err)
	}
	sc.calls = nil
	o.Binary = []byte("the file for the new worker")
	l, err := Install(o)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(o.Root, BinaryPath)); string(got) != "the file for the new worker" {
		t.Fatalf("binary %q", got)
	}
	if strings.Join(sc.calls, "|") != "daemon-reload|enable --now v2v-guest.service|restart v2v-guest.service" {
		t.Fatalf("systemctl calls %v", sc.calls)
	}
	if !hasObject(l.Objects, pin) || len(l.Objects) != 4 {
		t.Fatalf("the ledger %v lost the tracker's pin or listed an object twice", l.Objects)
	}
	if _, err := Uninstall(o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pin); err == nil {
		t.Fatal("uninstall left the pin made before the second install")
	}
}

func TestTheFirstInstallDoesNotRestartTheService(t *testing.T) {
	sc := &fakeSystemctl{}
	if _, err := Install(opts(t, sc)); err != nil {
		t.Fatal(err)
	}
	for _, c := range sc.calls {
		if strings.HasPrefix(c, "restart") {
			t.Fatalf("calls %v", sc.calls)
		}
	}
}

func hasObject(objs []Object, path string) bool {
	for _, o := range objs {
		if o.Path == path {
			return true
		}
	}
	return false
}
