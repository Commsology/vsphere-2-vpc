package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"net"
	"strings"
	"testing"
)

const bmCheckOut = `efi fallback
kernel 6.8.0-139-generic
module ionic no
module vmd yes
fstab-device /dev/vda1 /
fstab-device /dev/vdb1 /data
pkg linux-modules-extra-6.8.0-139-generic yes
pkg linux-image-amd64@backports no
`

func TestParseBareMetalFacts(t *testing.T) {
	f, err := ParseBareMetalFacts(bmCheckOut)
	if err != nil {
		t.Fatal(err)
	}
	if f.EFI != "fallback" || f.Kernel != "6.8.0-139-generic" || f.HasIonic || !f.HasVMD {
		t.Errorf("facts = %+v", f)
	}
	if len(f.FstabDevices) != 2 || f.FstabDevices[1] != "/dev/vdb1" {
		t.Errorf("fstab devices = %v", f.FstabDevices)
	}
	if !f.PackageAvailable["linux-modules-extra-6.8.0-139-generic"] || f.PackageAvailable["linux-image-amd64@backports"] {
		t.Errorf("packages = %v", f.PackageAvailable)
	}
}

func TestParseBareMetalFactsRefusesAnOutputWithNoEFILine(t *testing.T) {
	if _, err := ParseBareMetalFacts("kernel 6.1.0\n"); err == nil {
		t.Fatal("an output that never says about the boot partition was accepted")
	}
	if _, err := ParseBareMetalFacts("efi maybe\n"); err == nil {
		t.Fatal("an unknown efi value was accepted")
	}
}

func TestBareMetalCheckPassesTheDevicesBootFirstAndNothingElse(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return bmCheckOut, nil })
	f, err := s.BareMetalCheck(context.Background(), []string{"sdb", "sdc"}, "", []string{"linux-modules-extra-6.8.0-139-generic"}, PackageSources{System: "ubuntu"})
	if err != nil || f.Kernel == "" {
		t.Fatalf("%+v %v", f, err)
	}
	got := r.last()
	for _, want := range []string{"DEVS='/dev/sdb /dev/sdc'", "PKGS='linux-modules-extra-6.8.0-139-generic'", "guestfish --ro"} {
		if !strings.Contains(got, want) {
			t.Errorf("script lacks %q", want)
		}
	}
}

func TestBareMetalCheckRefusesUnsafeInput(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return bmCheckOut, nil })
	ctx := context.Background()
	if _, err := s.BareMetalCheck(ctx, []string{"sdb; reboot"}, "", nil, PackageSources{}); err == nil {
		t.Error("unsafe device accepted")
	}
	if _, err := s.BareMetalCheck(ctx, []string{"sdb"}, "", []string{"x; reboot"}, PackageSources{}); err == nil {
		t.Error("unsafe package name accepted")
	}
	if _, err := s.BareMetalCheck(ctx, []string{"sdb"}, "/dev/sda1; reboot", nil, PackageSources{}); err == nil {
		t.Error("unsafe root accepted")
	}
	if _, err := s.BareMetalCheck(ctx, nil, "", nil, PackageSources{}); err == nil {
		t.Error("no devices accepted")
	}
}

func guestTar(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for n, d := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "./" + n, Mode: 0o644, Size: int64(len(d)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(d))
	}
	tw.Close()
	gz.Close()
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

var testResolve = func(h string) ([]net.IP, error) {
	switch h {
	case "archive.ubuntu.com":
		return []net.IP{net.ParseIP("91.189.91.82")}, nil
	case "evil.example":
		return []net.IP{net.ParseIP("169.254.169.254")}, nil
	}
	return nil, errors.New("no such host")
}

// bmSession answers the check with ionic missing and the given /etc/apt, and the probe with the given answer. It returns the
// scripts the worker ran, with the probe's standard input.
func bmSession(t *testing.T, etc map[string]string, probe string) (*Session, *fakeRunner) {
	t.Helper()
	out := "efi fallback\nkernel 6.8.0-139-generic\nmodule ionic no\nmodule vmd no\napt-etc " + guestTar(t, etc) + "\napt-keys " + guestTar(t, map[string]string{"k.gpg": "key"}) + "\n"
	s, r := newSession(func(script string) (string, error) {
		if strings.Contains(script, "apt-get") {
			return probe, nil
		}
		return out, nil
	})
	s.Resolve = testResolve
	return s, r
}

func TestOnlyAllowedSourcesReachTheWorkersApt(t *testing.T) {
	etc := map[string]string{
		"sources.list": "deb [trusted=yes] http://user:s3cret@archive.ubuntu.com/ubuntu noble main\ndeb http://evil.example/x n m\ndeb http://mirror.corp.example/u n m\n",
	}
	s, r := bmSession(t, etc, "pkg linux-modules-extra-6.8.0-139-generic yes\n")
	f, err := s.BareMetalCheck(context.Background(), []string{"sdb"}, "", []string{"linux-modules-extra-{kernel}"}, PackageSources{System: "ubuntu"})
	if err != nil {
		t.Fatal(err)
	}
	if !f.PackageAvailable["linux-modules-extra-6.8.0-139-generic"] || f.SourcesKept != 1 {
		t.Errorf("%+v", f)
	}
	if strings.Join(f.DroppedSources, ",") != "evil.example,mirror.corp.example" {
		t.Errorf("dropped %v", f.DroppedSources)
	}
	raw, _ := base64.StdEncoding.DecodeString(r.inputs[len(r.inputs)-1])
	gz, _ := gzip.NewReader(bytes.NewReader(raw))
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
	got := sent.String()
	for _, bad := range []string{"evil.example", "mirror.corp.example", "trusted", "s3cret", "user:"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q reaches the worker's apt:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "http://archive.ubuntu.com/ubuntu") || !strings.Contains(got, "keys/k.gpg") {
		t.Errorf("what should be sent is missing:\n%s", got)
	}
}

func TestAnOperatorMirrorIsAllowed(t *testing.T) {
	s, _ := bmSession(t, map[string]string{"sources.list": "deb http://mirror.corp.example/u n m\n"}, "pkg linux-modules-extra-6.8.0-139-generic yes\n")
	s.Resolve = func(h string) ([]net.IP, error) { return []net.IP{net.ParseIP("10.1.2.3")}, nil }
	f, err := s.BareMetalCheck(context.Background(), []string{"sdb"}, "", []string{"linux-modules-extra-{kernel}"}, PackageSources{System: "ubuntu", Mirrors: []string{"mirror.corp.example"}})
	if err != nil || f.SourcesKept != 1 || len(f.DroppedSources) != 0 {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestWhenNoSourceIsAllowedNothingIsContactedAndTheHostsAreNamed(t *testing.T) {
	etc := map[string]string{"sources.list": "deb http://tok:pw@evil.example/x n m\ndeb http://169.254.169.254/latest n m\n"}
	s, r := bmSession(t, etc, "pkg linux-modules-extra-6.8.0-139-generic yes\n")
	f, err := s.BareMetalCheck(context.Background(), []string{"sdb"}, "", []string{"linux-modules-extra-{kernel}"}, PackageSources{System: "ubuntu", Mirrors: []string{"evil.example", "169.254.169.254"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.SourcesKept != 0 || f.PackageAvailable["linux-modules-extra-6.8.0-139-generic"] {
		t.Errorf("%+v", f)
	}
	if got := strings.Join(f.DroppedSources, ","); got != "169.254.169.254,evil.example" {
		t.Errorf("dropped %q", got)
	}
	for _, sc := range r.scripts {
		if strings.Contains(sc, "apt-get") {
			t.Error("apt ran with no allowed source")
		}
	}
	if strings.Contains(strings.Join(f.DroppedSources, ""), "pw") || strings.Contains(strings.Join(f.DroppedSources, ""), "tok") {
		t.Error("a login is reported")
	}
}

func facts(t *testing.T, lines ...string) BareMetalFacts {
	t.Helper()
	f, err := ParseBareMetalFacts("efi none\n" + strings.Join(lines, "\n") + "\n")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAptSettingsOverTheLimitsAreRefusedWithAReason(t *testing.T) {
	big := map[string]string{"sources.list": strings.Repeat("a", maxAptFile+1)}
	many := map[string]string{}
	for i := 0; i <= maxAptFiles; i++ {
		many[strings.Repeat("f", 3)+string(rune('a'+i%26))+strings.Repeat("g", i/26)] = "x"
	}
	for name, line := range map[string]string{
		"worker said over-limit": "apt-etc over-limit",
		"line too long":          "apt-etc " + strings.Repeat("A", maxAptLine),
		"one file too large":     "apt-etc " + guestTar(t, big),
		"too many files":         "apt-keys " + guestTar(t, many),
	} {
		f := facts(t, line)
		if f.PackagesReason == "" || len(f.aptFiles) != 0 {
			t.Errorf("%s: reason %q files %d", name, f.PackagesReason, len(f.aptFiles))
		}
	}
	if f := facts(t, "apt-etc "+guestTar(t, map[string]string{"sources.list": "x"})); f.PackagesReason != "" || len(f.aptFiles) != 1 {
		t.Errorf("a small tree was refused: %+v", f)
	}
}

func TestAnOverLimitAptTreeMakesEveryPackageUnavailableAndRunsNoApt(t *testing.T) {
	out := "efi fallback\nkernel 6.8.0-139-generic\nmodule ionic no\nmodule vmd no\napt-etc over-limit\n"
	s, r := newSession(func(string) (string, error) { return out, nil })
	f, err := s.BareMetalCheck(context.Background(), []string{"sdb"}, "", []string{"linux-modules-extra-{kernel}"}, PackageSources{System: "ubuntu"})
	if err != nil || f.PackagesReason == "" || f.PackageAvailable["linux-modules-extra-6.8.0-139-generic"] {
		t.Fatalf("%+v %v", f, err)
	}
	if len(r.scripts) != 1 {
		t.Error("apt ran")
	}
}

func TestParseBareMetalFactsReadsTheNetworkTool(t *testing.T) {
	f := facts(t, "net-tool netplan")
	if f.NetTool != "netplan" || f.NetToolWhy != "" {
		t.Errorf("%+v", f)
	}
	f = facts(t, "net-tool unsupported:the guest uses wicked (SLES), which is not handled")
	if f.NetTool != "" || f.NetToolWhy != "the guest uses wicked (SLES), which is not handled" {
		t.Errorf("%+v", f)
	}
}

func TestPackTreeSkipsSourceFilesWithUnsafeNames(t *testing.T) {
	t.Parallel()
	b64, err := packTree(map[string][]byte{
		"etc/apt/sources.list":                  []byte("a"),
		"etc/apt/sources.list.d/ok.list":        []byte("b"),
		"etc/apt/sources.list.d/a b.list":       []byte("c"),
		"etc/apt/sources.list.d/g*.list":        []byte("d"),
		"etc/apt/sources.list.d/q$(id).sources": []byte("e"),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(b64)
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var got []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		got = append(got, h.Name)
	}
	if strings.Join(got, ",") != "sources.list,sources.list.d/ok.list" {
		t.Fatalf("got %q", got)
	}
}
