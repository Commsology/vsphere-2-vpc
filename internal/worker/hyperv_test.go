package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func hvFetch() HyperVFetch {
	return HyperVFetch{ShareHost: "hv.example", ShareName: "VMShare", Username: `HV\admin`, Password: hvPasswordGo,
		Disks: []HyperVDisk{{Device: "vdb", Format: "vhdx", Path: "VMs/web01/Virtual Hard Disks/web01.vhdx"}, {Device: "vdc", Format: "vpc", Path: "VMs/web01/data.vhd"}}}
}

const hvPasswordGo = "p w\"$`x`\\9"

func TestStartHyperVFetchSendsEveryValueOnStandardInputAndNoneInTheScript(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartHyperVFetch(context.Background(), hvFetch()); err != nil {
		t.Fatal(err)
	}
	script := r.last()
	for _, leak := range []string{hvPasswordGo, b64(hvPasswordGo), "admin", "hv.example", "VMShare", "web01"} {
		if strings.Contains(script, leak) {
			t.Fatalf("the script text, which holds the environment and is part of the command line, shows %q", leak)
		}
	}
	for _, v := range []string{"TARGET_DEVS='vdb vdc'", "NO_ENCRYPTION='0'"} {
		if !strings.Contains(script, v) {
			t.Errorf("the script is missing %s:\n%s", v, script)
		}
	}
	in := r.inputs[len(r.inputs)-1]
	lines := strings.Split(strings.TrimSpace(in), "\n")
	want := []string{"SHARE " + b64("//hv.example/VMShare"), "USER " + b64(`HV\admin`), "PASS " + b64(hvPasswordGo),
		"DISK vdb vhdx " + b64("VMs/web01/Virtual Hard Disks/web01.vhdx"), "DISK vdc vpc " + b64("VMs/web01/data.vhd")}
	want[4] = "DISK vdc vpc " + b64("VMs/web01/data.vhd")
	if len(lines) != 5 || lines[0] != want[0] || lines[1] != want[1] || lines[2] != want[2] || lines[3] != want[3] || lines[4] != want[4] {
		t.Fatalf("standard input:\n%s\nwant\n%s", in, strings.Join(want, "\n"))
	}
}

func TestStartHyperVFetchSendsTheKerberosSettingsOnStandardInputOnly(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	f := hvFetch()
	f.Username = "svc-v2v"
	f.KrbRealm, f.KrbConf = "CORP.EXAMPLE.COM", "[libdefaults]\n  default_realm = CORP.EXAMPLE.COM\n"
	if err := s.StartHyperVFetch(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	in := r.inputs[len(r.inputs)-1]
	for _, want := range []string{"KRBREALM " + b64("CORP.EXAMPLE.COM") + "\n", "KRBCONF " + b64(f.KrbConf) + "\n"} {
		if !strings.Contains(in, want) {
			t.Errorf("standard input lacks %q:\n%s", want, in)
		}
	}
	if strings.Contains(r.last(), "CORP") {
		t.Errorf("the script text shows the realm:\n%s", r.last())
	}
	g := hvFetch()
	s2, r2 := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s2.StartHyperVFetch(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r2.inputs[len(r2.inputs)-1], "KRB") {
		t.Error("a Basic fetch sends no Kerberos lines")
	}
}

func TestStartHyperVFetchRefusesUnsafeKerberosValues(t *testing.T) {
	for name, mod := range map[string]func(*HyperVFetch){
		"realm with newline": func(f *HyperVFetch) { f.KrbRealm = "CORP\nX" },
		"realm with space":   func(f *HyperVFetch) { f.KrbRealm = "CORP X" },
		"no conf":            func(f *HyperVFetch) { f.KrbConf = "" },
		"user with realm":    func(f *HyperVFetch) { f.Username = "svc@corp" },
		"user with domain":   func(f *HyperVFetch) { f.Username = `CORP\svc` },
	} {
		f := hvFetch()
		f.Username, f.KrbRealm, f.KrbConf = "svc", "CORP.EXAMPLE.COM", "[libdefaults]\n"
		mod(&f)
		s, r := newSession(func(string) (string, error) { return "started\n", nil })
		err := s.StartHyperVFetch(context.Background(), f)
		if err == nil || len(r.inputs) != 0 || strings.Contains(err.Error(), hvPasswordGo) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStartHyperVFetchPassesTheNoEncryptionSettingAsAPlainFlag(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	f := hvFetch()
	f.NoEncryption = true
	if err := s.StartHyperVFetch(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "NO_ENCRYPTION='1'") {
		t.Fatalf("script:\n%s", r.last())
	}
}

func TestStartHyperVFetchTellsTheScriptToWriteEveryByteOnlyWhenAsked(t *testing.T) {
	for _, whole := range []bool{true, false} {
		s, r := newSession(func(string) (string, error) { return "started\n", nil })
		f := hvFetch()
		f.WholeDrive = whole
		if err := s.StartHyperVFetch(context.Background(), f); err != nil {
			t.Fatal(err)
		}
		want := "WHOLE_DRIVE=''"
		if whole {
			want = "WHOLE_DRIVE='1'"
		}
		if script := r.last(); !strings.Contains(script, want) {
			t.Errorf("whole drive %v: the script lacks %s:\n%s", whole, want, script)
		}
	}
}

func TestStartHyperVFetchRefusesUnsafeValuesAndNeverEchoesThePassword(t *testing.T) {
	bad := map[string]func(*HyperVFetch){
		"device":           func(f *HyperVFetch) { f.Disks[0].Device = "../vdb" },
		"format":           func(f *HyperVFetch) { f.Disks[0].Format = "raw" },
		"dot dot":          func(f *HyperVFetch) { f.Disks[0].Path = "VMs/../../etc/shadow" },
		"absolute":         func(f *HyperVFetch) { f.Disks[0].Path = "/etc/shadow" },
		"newline path":     func(f *HyperVFetch) { f.Disks[0].Path = "a\nb.vhdx" },
		"quote path":       func(f *HyperVFetch) { f.Disks[0].Path = `a"b.vhdx` },
		"backslash path":   func(f *HyperVFetch) { f.Disks[0].Path = `a\b.vhdx` },
		"no disks":         func(f *HyperVFetch) { f.Disks = nil },
		"host":             func(f *HyperVFetch) { f.ShareHost = "hv;rm" },
		"share name":       func(f *HyperVFetch) { f.ShareName = "a/b" },
		"newline password": func(f *HyperVFetch) { f.Password = "a\nb" },
		"empty password":   func(f *HyperVFetch) { f.Password = "" },
		"newline user":     func(f *HyperVFetch) { f.Username = "a\nb" },
	}
	for name, mod := range bad {
		s, r := newSession(func(string) (string, error) { return "started\n", nil })
		f := hvFetch()
		mod(&f)
		err := s.StartHyperVFetch(context.Background(), f)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), hvPasswordGo) {
			t.Errorf("%s: the error shows the password", name)
		}
		if len(r.inputs) != 0 {
			t.Errorf("%s: something was sent to the worker", name)
		}
	}
}

func TestStartHyperVFetchMountRefusalIsAHelpCodeThatNamesTheEncryptionSetting(t *testing.T) {
	s, _ := newSession(func(string) (string, error) {
		return "", errors.New("exit 3: the SMB share could not be mounted: mount error(95): Operation not supported")
	})
	err := s.StartHyperVFetch(context.Background(), hvFetch())
	if help.CodeOf(err) != "hyperv-share-mount-failed" || !strings.Contains(err.Error(), "Operation not supported") ||
		!strings.Contains(err.Error(), "HYPERV_SMB_NO_ENCRYPTION") {
		t.Fatalf("got %v", err)
	}
	s, _ = newSession(func(string) (string, error) { return "", errors.New("exit 1: no tmpfs") })
	if err := s.StartHyperVFetch(context.Background(), hvFetch()); err == nil || !strings.Contains(err.Error(), "could not start the Hyper-V fetch") {
		t.Fatalf("got %v", err)
	}
}

func TestHyperVStatusReadsProgressAndFinishedDisks(t *testing.T) {
	s, _ := newSession(func(string) (string, error) {
		return "running\nprogress write 500 2000\ndisk vdb 1000\nlog qemu-img: working\n", nil
	})
	st, err := s.HyperVStatus(context.Background())
	if err != nil || st.Done || st.Phase != "write" || st.Bytes != 500 || st.Total != 2000 || len(st.Disks) != 1 || st.Disks[0].Device != "vdb" ||
		st.Disks[0].Bytes != 1000 || st.Tail != "qemu-img: working" {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestHyperVStatusExitCodesBecomeHelpCodes(t *testing.T) {
	for code, want := range map[string]string{"3": "hyperv-share-mount-failed", "5": "hyperv-disk-file-missing", "6": "hyperv-disk-write-failed", "10": "hyperv-disk-read-failed",
		"7": "hyperv-disk-too-large", "8": "hyperv-fetch-stopped", "9": "hyperv-disk-image-unsafe", "2": "hyperv-fetch-failed"} {
		s, _ := newSession(func(string) (string, error) { return "exit " + code + "\nlog something went wrong\n", nil })
		st, err := s.HyperVStatus(context.Background())
		if err != nil || !st.Done {
			t.Fatalf("%s: %+v %v", code, st, err)
		}
		if got := help.CodeOf(st.Err()); got != want {
			t.Errorf("exit %s: code %q, want %q", code, got, want)
		}
	}
	s, _ := newSession(func(string) (string, error) { return "exit 0\n", nil })
	if st, _ := s.HyperVStatus(context.Background()); st.Err() != nil {
		t.Fatal("exit 0 is success")
	}
	s, _ = newSession(func(string) (string, error) { return "garbage\n", nil })
	if _, err := s.HyperVStatus(context.Background()); err == nil {
		t.Fatal("unreadable status accepted")
	}
}

func TestRemoveHyperVFetchRunsTheCleanupScript(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.RemoveHyperVFetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "hyperv.pid") {
		t.Fatalf("script:\n%s", r.last())
	}
}

func TestCheckDiskInfoAcceptsAPlainVHDXAndVHDAndRefusesTheRest(t *testing.T) {
	file := "/mnt/v2v-hyperv/VMs/web01.vhdx"
	ok := `{"filename": "` + file + `", "format": "vhdx", "virtual-size": 100, "format-specific": {"type": "vhdx", "data": {"log-guid": "x"}}}`
	if err := CheckDiskInfo([]byte(ok), file, "vhdx"); err != nil {
		t.Fatal(err)
	}
	vpc := `{"filename": "` + file + `", "format": "vpc", "virtual-size": 100}`
	if err := CheckDiskInfo([]byte(vpc), file, "vpc"); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ json, format string }{
		"backing":        {`{"filename": "` + file + `", "format": "vhdx", "backing-filename": "/etc/shadow"}`, "vhdx"},
		"full backing":   {`{"filename": "` + file + `", "format": "vhdx", "full-backing-filename": "/etc/shadow"}`, "vhdx"},
		"other format":   {ok, "vpc"},
		"raw":            {`{"filename": "` + file + `", "format": "raw"}`, "vhdx"},
		"foreign extent": {`{"filename": "` + file + `", "format": "vhdx", "format-specific": {"data": {"extents": [{"filename": "/etc/shadow"}]}}}`, "vhdx"},
		"unreadable":     {`not json`, "vhdx"},
		"unknown format": {ok, "qcow2"},
	} {
		if err := CheckDiskInfo([]byte(tc.json), file, tc.format); help.CodeOf(err) != "hyperv-disk-image-unsafe" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// the rule for a VMDK is the one CheckImageInfo has always had
	vmdk := `{"filename": "f", "format": "vmdk", "format-specific": {"data": {"extents": [{"filename": "f"}]}}}`
	if err := CheckDiskInfo([]byte(vmdk), "f", "vmdk"); err != nil {
		t.Fatal(err)
	}
}

func TestEveryStockUserDataInstallsCifsUtilsForHyperVMoves(t *testing.T) {
	for name, u := range map[string]string{"linux": UserData(), "windows": WindowsUserData()} {
		if strings.Count(u, "  - cifs-utils\n") != 1 {
			t.Errorf("%s user data must list cifs-utils once", name)
		}
	}
}

// the fetch scripts read qemu-img's JSON with python3, so every worker must have it
// a Kerberos mount needs kinit and the kernel's key store, so every worker has krb5-user and keyutils
func TestEveryStockUserDataInstallsTheKerberosToolsForHyperVMoves(t *testing.T) {
	for name, u := range map[string]string{"linux": UserData(), "windows": WindowsUserData()} {
		for _, pkg := range []string{"krb5-user", "keyutils"} {
			if strings.Count(u, "  - "+pkg+"\n") != 1 {
				t.Errorf("%s user data must list %s once", name, pkg)
			}
		}
	}
}

func TestEveryStockUserDataInstallsPython3ForTheFetchScripts(t *testing.T) {
	for name, u := range map[string]string{"linux": UserData(), "windows": WindowsUserData()} {
		if strings.Count(u, "  - python3\n") != 1 {
			t.Errorf("%s user data must list python3 once", name)
		}
	}
}

func TestTheMountFailureTextNamesTheKerberosCauses(t *testing.T) {
	msg := help.Errorf("hyperv-share-mount-failed", "x").Error()
	for _, want := range []string{"HYPERV_AUTH=kerberos", "clock", "TCP 88"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the text lacks %q: %s", want, msg)
		}
	}
}

func TestStartHyperVFetchSendsTheHostAddressOnStandardInputOnlyAndRefusesAnythingThatIsNotAnAddress(t *testing.T) {
	kerberos := func(f *HyperVFetch) {
		f.Username, f.KrbRealm, f.KrbConf = "svc", "CORP.EXAMPLE.COM", "[libdefaults]\n"
	}
	f := hvFetch()
	kerberos(&f)
	f.HostAddr = "10.250.108.70"
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartHyperVFetch(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if in := r.inputs[len(r.inputs)-1]; !strings.Contains(in, "HOSTADDR "+b64("10.250.108.70")+"\n") {
		t.Errorf("standard input lacks the host address:\n%s", in)
	}
	if strings.Contains(r.last(), "10.250.108.70") {
		t.Errorf("the script text shows the address:\n%s", r.last())
	}
	for name, mod := range map[string]func(*HyperVFetch){
		"a name":       func(f *HyperVFetch) { f.HostAddr = "hv.example" },
		"two words":    func(f *HyperVFetch) { f.HostAddr = "10.0.0.1 evil" },
		"with Basic":   func(f *HyperVFetch) { f.KrbRealm, f.KrbConf, f.Username = "", "", `HV\admin` },
		"with newline": func(f *HyperVFetch) { f.HostAddr = "10.0.0.1\n6.6.6.6" },
	} {
		g := hvFetch()
		kerberos(&g)
		g.HostAddr = "10.250.108.70"
		mod(&g)
		s, r := newSession(func(string) (string, error) { return "started\n", nil })
		if err := s.StartHyperVFetch(context.Background(), g); err == nil || len(r.inputs) != 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheMountFailureTextNamesTheHostAddressSetting(t *testing.T) {
	if msg := help.Errorf("hyperv-share-mount-failed", "x").Error(); !strings.Contains(msg, "HYPERV_HOST_ADDR") {
		t.Errorf("the text lacks HYPERV_HOST_ADDR: %s", msg)
	}
}
