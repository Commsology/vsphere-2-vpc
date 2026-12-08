package worker

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const ovaURL = "https://s3.eu-de.example/bucket/web01.ova?X-Amz-Signature=SECRETSIG123&X-Amz-Expires=3600"

func ovaFetch() OVAFetch {
	return OVAFetch{URL: ovaURL, SHA256: strings.Repeat("ab", 32), IP: "93.184.216.34", TotalBytes: 1000, ScratchBytes: 200 << 30,
		Disks: []OVADisk{{Device: "vdb", File: "web01-disk1.vmdk"}, {Device: "vdc", File: "web01-disk2.vmdk"}}}
}

func TestStartOVAFetchSendsTheURLOnStandardInputOnly(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartOVAFetch(context.Background(), ovaFetch()); err != nil {
		t.Fatal(err)
	}
	script := r.last()
	for _, leak := range []string{"SECRETSIG123", "X-Amz", "s3.eu-de.example", "bucket/web01"} {
		if strings.Contains(script, leak) {
			t.Fatalf("the script text, which holds the environment and is part of the command line, shows %q", leak)
		}
	}
	in := r.inputs[len(r.inputs)-1]
	lines := strings.Split(strings.TrimSpace(in), "\n")
	if len(lines) != 4 || lines[0] != "URL "+ovaURL {
		t.Fatalf("standard input: %q", in)
	}
	want := "DISK vdb " + base64.StdEncoding.EncodeToString([]byte("web01-disk1.vmdk"))
	if lines[2] != want {
		t.Fatalf("disk line %q, want %q", lines[1], want)
	}
	for _, v := range []string{"SHA256='" + strings.Repeat("ab", 32) + "'", "TOTAL_BYTES='1000'", "TARGET_DEVS='vdb vdc'"} {
		if !strings.Contains(script, v) {
			t.Errorf("the script is missing %s:\n%s", v, script)
		}
	}
}

func TestStartOVAFetchTellsTheScriptToWriteEveryByteOnlyWhenAsked(t *testing.T) {
	for _, whole := range []bool{true, false} {
		s, r := newSession(func(string) (string, error) { return "started\n", nil })
		f := ovaFetch()
		f.WholeDrive = whole
		if err := s.StartOVAFetch(context.Background(), f); err != nil {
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

func TestStartOVAFetchRefusesUnsafeValuesAndNeverEchoesTheQuery(t *testing.T) {
	bad := map[string]func(*OVAFetch){
		"http":       func(f *OVAFetch) { f.URL = "http://x.example/a.ova?sig=SECRETSIG123" },
		"space":      func(f *OVAFetch) { f.URL = "https://x.example/a b.ova?sig=SECRETSIG123" },
		"quote":      func(f *OVAFetch) { f.URL = `https://x.example/a.ova?sig="SECRETSIG123` },
		"newline":    func(f *OVAFetch) { f.URL = "https://x.example/a.ova?sig=SECRETSIG123\nDISK vdz Zm9v" },
		"device":     func(f *OVAFetch) { f.Disks[0].Device = "vdb; reboot" },
		"file slash": func(f *OVAFetch) { f.Disks[0].File = "../etc/passwd" },
		"file dash":  func(f *OVAFetch) { f.Disks[0].File = "-rf.vmdk" },
		"sha":        func(f *OVAFetch) { f.SHA256 = "nothex" },
		"no disks":   func(f *OVAFetch) { f.Disks = nil },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			f := ovaFetch()
			f.Disks = append([]OVADisk(nil), f.Disks...)
			mutate(&f)
			s, r := newSession(func(string) (string, error) { return "started\n", nil })
			err := s.StartOVAFetch(context.Background(), f)
			if err == nil {
				t.Fatal("must be refused")
			}
			if strings.Contains(err.Error(), "SECRETSIG123") {
				t.Fatalf("the refusal shows the query: %v", err)
			}
			if len(r.scripts) != 0 {
				t.Fatal("nothing may be sent to the worker")
			}
		})
	}
}

func TestStartOVAFetchErrorFromTheWorkerIsWrapped(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "", errors.New("exit 1: no scratch device") })
	err := s.StartOVAFetch(context.Background(), ovaFetch())
	if err == nil || !strings.Contains(err.Error(), "could not start the OVA fetch") || !strings.Contains(err.Error(), "no scratch device") {
		t.Fatalf("got %v", err)
	}
}

func TestOVAStatusReadsProgressAndFinishedDisks(t *testing.T) {
	s, _ := newSession(func(string) (string, error) {
		return "running\nprogress write 5000 9000\ndisk vdb 4000\nlog qemu: (55.00/100%)\n", nil
	})
	st, err := s.OVAStatus(context.Background())
	if err != nil || st.Done || st.Phase != "write" || st.Bytes != 5000 || st.Total != 9000 {
		t.Fatalf("%+v %v", st, err)
	}
	if len(st.Disks) != 1 || st.Disks[0].Device != "vdb" || st.Disks[0].Bytes != 4000 {
		t.Fatalf("disks %+v", st.Disks)
	}
	if !strings.Contains(st.Tail, "55.00") {
		t.Fatalf("tail %q", st.Tail)
	}
	if st.Err() != nil {
		t.Fatal("a running fetch has no error")
	}
}

func TestOVAStatusExitCodesBecomeHelpCodes(t *testing.T) {
	cases := []struct {
		out, code string
	}{
		{"exit 0\nprogress done 1 1\n", ""},
		{"exit 3\nlog sha256 mismatch: want aa got bb\n", "ova-checksum-mismatch"},
		{"exit 4\nlog curl: (22) The requested URL returned error: 403\n", "ova-download-failed"},
		{"exit 5\nlog the OVA holds no disk file named web01-disk1.vmdk\n", "ova-disk-missing"},
		{"exit 6\nlog qemu-img: error\n", "ova-disk-write-failed"},
		{"exit 8\n", "ova-fetch-stopped"},
		{"exit 10\nlog curl connected to 10.0.0.1, not the checked address 93.184.216.34\n", "ova-fetch-address-changed"},
	}
	for _, c := range cases {
		s, _ := newSession(func(string) (string, error) { return c.out, nil })
		st, err := s.OVAStatus(context.Background())
		if err != nil || !st.Done {
			t.Fatalf("%q: %+v %v", c.out, st, err)
		}
		if got := help.CodeOf(st.Err()); got != c.code {
			t.Errorf("%q: code %q, want %q (%v)", c.out, got, c.code, st.Err())
		}
	}
}

func TestOVAStatusChecksumMismatchNamesBothSums(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "exit 3\nlog sha256 mismatch: want aa11 got bb22\n", nil })
	st, _ := s.OVAStatus(context.Background())
	if msg := st.Err().Error(); !strings.Contains(msg, "aa11") || !strings.Contains(msg, "bb22") {
		t.Fatalf("%s", msg)
	}
}

func TestOVAStatusUnreadableFirstLineIsAnError(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "what\n", nil })
	if _, err := s.OVAStatus(context.Background()); err == nil {
		t.Fatal("must fail")
	}
}

func TestRemoveOVAScratchRunsTheCleanupScript(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.RemoveOVAScratch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "ova.tar") {
		t.Fatalf("not the cleanup script:\n%s", r.last())
	}
}

func TestStartOVAFetchSendsTheCheckedAddressOnStandardInputBesideTheURL(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	f := ovaFetch()
	if err := s.StartOVAFetch(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(r.inputs[len(r.inputs)-1]), "\n")
	if len(lines) != 4 || lines[1] != "RESOLVE s3.eu-de.example 443 93.184.216.34" {
		t.Fatalf("standard input: %q", lines)
	}
	if strings.Contains(r.last(), "93.184.216.34") {
		t.Fatal("the script text shows the address")
	}
	f.IP = "not an address"
	if err := s.StartOVAFetch(context.Background(), f); err == nil {
		t.Fatal("a bad checked address must be refused")
	}
	f.IP = ""
	if err := s.StartOVAFetch(context.Background(), f); err == nil {
		t.Fatal("a fetch with no checked address must be refused")
	}
}

func TestStartOVAFetchSendsTheNormalisedHostAndRefusesOneThatIsNotPlain(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	f := ovaFetch()
	f.URL = "https://S3.EU-DE.Example.:8443/bucket/web01.ova?X-Amz-Signature=SECRETSIG123"
	if err := s.StartOVAFetch(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if in := r.inputs[len(r.inputs)-1]; !strings.Contains(in, "\nRESOLVE s3.eu-de.example 8443 93.184.216.34\n") {
		t.Fatalf("standard input: %q", in)
	}
	f.URL = "https://bad_host.example/a.ova"
	if err := s.StartOVAFetch(context.Background(), f); help.CodeOf(err) != "ova-url-refused" {
		t.Fatalf("%v", err)
	}
}

func TestStartOVAFetchPinsAnAddressLiteralToItself(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	f := ovaFetch()
	f.URL, f.IP = "https://[2001:db8::1]/a.ova", "2001:db8::1"
	if err := s.StartOVAFetch(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if in := r.inputs[len(r.inputs)-1]; !strings.Contains(in, "\nRESOLVE 2001:db8::1 443 2001:db8::1\n") {
		t.Fatalf("standard input: %q", in)
	}
}

func TestTheFetchScriptPinsTheAddressFollowsNoRedirectAndChecksTheArchiveAndTheImage(t *testing.T) {
	b, err := scripts.ReadFile("scripts/ova-fetch.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{"--connect-to", "--max-redirs 0", "--proto =https", "%{remote_ip}", "tar -tvf", "qemu-img info --output=json -f vmdk", "--no-same-owner --no-same-permissions", `[ ! -L`} {
		if !strings.Contains(text, want) {
			t.Errorf("the fetch script lacks %q", want)
		}
	}
	if strings.Contains(text, "--location") || strings.Contains(text, "--max-redirs 3") {
		t.Error("the fetch script must not follow redirects")
	}
}

func TestOVAStatusExitNineIsAnUnsafeMember(t *testing.T) {
	s, _ := newSession(func(string) (string, error) {
		return "exit 9\nlog the OVA holds a member the worker will not take: link.vmdk is a symbolic link\n", nil
	})
	st, _ := s.OVAStatus(context.Background())
	if help.CodeOf(st.Err()) != "ova-member-unsafe" || !strings.Contains(st.Err().Error(), "symbolic link") {
		t.Fatalf("%v", st.Err())
	}
}
