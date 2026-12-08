package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/pkgmirror"
)

// checkedFacts is what BareMetalCheck returns for an Ubuntu guest without ionic whose sources name etc.
func checkedFacts(t *testing.T, etc map[string]string) BareMetalFacts {
	t.Helper()
	return facts(t, "kernel 6.8.0-139-generic", "module ionic no", "apt-etc "+guestTar(t, etc), "apt-keys "+guestTar(t, map[string]string{"k.gpg": "key"}))
}

const fetchOut = "deb " + extra + " linux-modules-extra-6.8.0-139-generic 6.8.0-139.149\ndeb " + regdb + " wireless-regdb 2024.07.04-0ubuntu1~24.04.1\n"

func sentTree(t *testing.T, b64 string) string {
	t.Helper()
	raw, _ := base64.StdEncoding.DecodeString(b64)
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var sent strings.Builder
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		var b bytes.Buffer
		b.ReadFrom(tr)
		sent.WriteString(h.Name + ": " + b.String() + "\n")
	}
	return sent.String()
}

func TestFetchDriverPackagesUsesOnlyAllowedSourcesAndReadsWhatWasFetched(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return fetchOut, nil })
	s.Resolve = testResolve
	f := checkedFacts(t, map[string]string{"sources.list": "deb [trusted=yes] http://u:pw@archive.ubuntu.com/ubuntu noble main\ndeb http://evil.example/x n m\n"})
	got, err := s.FetchDriverPackages(context.Background(), []string{"sdb", "sdc"}, "", f, []string{"linux-modules-extra-{kernel}"}, "same-kernel", PackageSources{System: "ubuntu"})
	if err != nil {
		t.Fatal(err)
	}
	want := []DriverPackage{{Name: "linux-modules-extra-6.8.0-139-generic", Version: "6.8.0-139.149", File: extra}, {Name: "wireless-regdb", Version: "2024.07.04-0ubuntu1~24.04.1", File: regdb}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("packages %+v", got)
	}
	sc := r.last()
	for _, w := range []string{"DEVS='/dev/sdb /dev/sdc'", "PKGS='linux-modules-extra-6.8.0-139-generic'", "KERNEL='6.8.0-139-generic'", "NIC_DRIVER='same-kernel'", "CACHE='" + DriverCache + "'", "KEYS_DIR='" + pkgmirror.KeysDir + "'", "--download-only"} {
		if !strings.Contains(sc, w) {
			t.Errorf("script lacks %q", w)
		}
	}
	tree := sentTree(t, r.inputs[len(r.inputs)-1])
	for _, bad := range []string{"evil.example", "trusted", "pw@"} {
		if strings.Contains(tree, bad) {
			t.Errorf("%q reaches the worker's apt:\n%s", bad, tree)
		}
	}
	if !strings.Contains(tree, "http://archive.ubuntu.com/ubuntu") || !strings.Contains(tree, "keys/k.gpg") {
		t.Errorf("tree:\n%s", tree)
	}
}

func TestFetchDriverPackagesDoesNothingWhenTheKernelHasIonic(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return fetchOut, nil })
	f := facts(t, "kernel 6.8.0-139-generic", "module ionic yes")
	got, err := s.FetchDriverPackages(context.Background(), []string{"sdb"}, "", f, []string{"linux-modules-extra-{kernel}"}, "same-kernel", PackageSources{System: "ubuntu"})
	if err != nil || len(got) != 0 || len(r.scripts) != 0 {
		t.Errorf("%v %v, %d scripts", got, err, len(r.scripts))
	}
}

func TestFetchDriverPackagesFailsWithTheReason(t *testing.T) {
	f := checkedFacts(t, map[string]string{"sources.list": "deb http://archive.ubuntu.com/ubuntu noble main\n"})
	for name, out := range map[string]string{
		"script failed":   "fetch-failed the packages are 9 bytes, over the limit of 1\n",
		"nothing fetched": "",
		"unsafe file":     "deb ../x.deb x 1\n",
	} {
		s, _ := newSession(func(string) (string, error) { return out, nil })
		s.Resolve = testResolve
		_, err := s.FetchDriverPackages(context.Background(), []string{"sdb"}, "", f, []string{"linux-modules-extra-{kernel}"}, "same-kernel", PackageSources{System: "ubuntu"})
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		if name == "script failed" && (err == nil || !strings.Contains(err.Error(), "over the limit")) {
			t.Errorf("reason lost: %v", err)
		}
	}
}

func TestFetchDriverPackagesNeedsAnAllowedSource(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return fetchOut, nil })
	s.Resolve = testResolve
	f := checkedFacts(t, map[string]string{"sources.list": "deb http://evil.example/x n m\n"})
	if _, err := s.FetchDriverPackages(context.Background(), []string{"sdb"}, "", f, []string{"linux-modules-extra-{kernel}"}, "same-kernel", PackageSources{System: "ubuntu"}); err == nil || len(r.scripts) != 0 {
		t.Errorf("err %v, %d scripts", err, len(r.scripts))
	}
}

func TestFetchDriverPackagesRefusesUnsafeInput(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return fetchOut, nil })
	s.Resolve = testResolve
	f := checkedFacts(t, map[string]string{"sources.list": "deb http://archive.ubuntu.com/ubuntu noble main\n"})
	ctx, src, pk := context.Background(), PackageSources{System: "ubuntu"}, []string{"linux-modules-extra-{kernel}"}
	if _, err := s.FetchDriverPackages(ctx, []string{"sdb; reboot"}, "", f, pk, "same-kernel", src); err == nil {
		t.Error("unsafe device accepted")
	}
	if _, err := s.FetchDriverPackages(ctx, []string{"sdb"}, "", f, []string{"x; reboot"}, "same-kernel", src); err == nil {
		t.Error("unsafe package accepted")
	}
	if _, err := s.FetchDriverPackages(ctx, []string{"sdb"}, "", f, pk, "any-kernel", src); err == nil {
		t.Error("unknown mode accepted")
	}
	bad := f
	bad.Kernel = "6.8; reboot"
	if _, err := s.FetchDriverPackages(ctx, []string{"sdb"}, "", bad, pk, "same-kernel", src); err == nil {
		t.Error("unsafe kernel accepted")
	}
	if len(r.scripts) != 0 {
		t.Error("a script ran")
	}
}
