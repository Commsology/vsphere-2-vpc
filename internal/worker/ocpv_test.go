package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const ocpvTokenGo = "exp-Tok3n-AbCdEf123456"

func ocpvFetch() OCPVFetch {
	return OCPVFetch{Token: ocpvTokenGo, IP: "10.1.2.3", CA: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
		Disks: []OCPVDisk{{Device: "vdb", Format: "gzip", URL: "https://Exp.Example./v/root.img.gz"}, {Device: "vdc", Format: "raw", URL: "https://exp.example/v/data.img"}}}
}

func TestStartOCPVFetchSendsTheTokenAndAddressesOnStandardInputAndNoneInTheScript(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartOCPVFetch(context.Background(), ocpvFetch()); err != nil {
		t.Fatal(err)
	}
	script := r.last()
	for _, leak := range []string{ocpvTokenGo, b64(ocpvTokenGo), "exp.example", "root.img", "10.1.2.3", "MIIB"} {
		if strings.Contains(script, leak) {
			t.Fatalf("the script text, which holds the environment and is part of the command line, shows %q", leak)
		}
	}
	if !strings.Contains(script, "TARGET_DEVS='vdb vdc'") {
		t.Errorf("the script is missing TARGET_DEVS:\n%s", script)
	}
	in := r.inputs[len(r.inputs)-1]
	want := "TOKEN " + b64(ocpvTokenGo) + "\nRESOLVE exp.example 443 10.1.2.3\nCA " + b64(ocpvFetch().CA) + "\n" +
		"DISK vdb gzip " + b64("https://Exp.Example./v/root.img.gz") + "\nDISK vdc raw " + b64("https://exp.example/v/data.img") + "\n"
	if in != want {
		t.Fatalf("standard input:\n%s\nwant\n%s", in, want)
	}
}

func TestStartOCPVFetchRefusesUnsafeValuesAndNeverEchoesTheToken(t *testing.T) {
	bad := map[string]func(*OCPVFetch){
		"device":         func(f *OCPVFetch) { f.Disks[0].Device = "../vdb" },
		"format":         func(f *OCPVFetch) { f.Disks[0].Format = "tar.gz" },
		"no disks":       func(f *OCPVFetch) { f.Disks = nil },
		"http":           func(f *OCPVFetch) { f.Disks[0].URL = "http://exp.example/a" },
		"user in url":    func(f *OCPVFetch) { f.Disks[0].URL = "https://u:p@exp.example/a" },
		"quote in url":   func(f *OCPVFetch) { f.Disks[0].URL = `https://exp.example/"a` },
		"space in url":   func(f *OCPVFetch) { f.Disks[0].URL = "https://exp.example/a b" },
		"two hosts":      func(f *OCPVFetch) { f.Disks[1].URL = "https://other.example/a" },
		"two ports":      func(f *OCPVFetch) { f.Disks[1].URL = "https://exp.example:8443/a" },
		"underscore":     func(f *OCPVFetch) { f.Disks[0].URL = "https://exp_x.example/a" },
		"not an ip":      func(f *OCPVFetch) { f.IP = "exp.example" },
		"empty token":    func(f *OCPVFetch) { f.Token = "" },
		"newline token":  func(f *OCPVFetch) { f.Token = "a\nb" },
		"space token":    func(f *OCPVFetch) { f.Token = "a b" },
		"certificate":    func(f *OCPVFetch) { f.CA = "not a certificate" },
		"binary in cert": func(f *OCPVFetch) { f.CA += "\x00" },
	}
	for name, mod := range bad {
		s, r := newSession(func(string) (string, error) { return "started\n", nil })
		f := ocpvFetch()
		mod(&f)
		err := s.StartOCPVFetch(context.Background(), f)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if len(r.inputs) != 0 {
			t.Errorf("%s: something was sent", name)
		}
		if strings.Contains(err.Error(), ocpvTokenGo) {
			t.Errorf("%s: the error shows the token: %v", name, err)
		}
	}
}

func TestStartOCPVFetchPinsAnIPv6AddressAndKeepsAPort(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	f := ocpvFetch()
	f.IP = "2001:db8::1"
	f.Disks = []OCPVDisk{{Device: "vdb", Format: "raw", URL: "https://exp.example:8443/v/a.img"}}
	if err := s.StartOCPVFetch(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if in := r.inputs[len(r.inputs)-1]; !strings.Contains(in, "RESOLVE exp.example 8443 2001:db8::1\n") {
		t.Fatalf("input %s", in)
	}
}

func TestOCPVStatusErrNamesWhatFailed(t *testing.T) {
	cases := map[int]string{4: "ocpv-download-failed", 5: "ocpv-download-failed", 6: "ocpv-disk-write-failed", 7: "ocpv-disk-too-large", 8: "ocpv-fetch-stopped",
		9: "ocpv-disk-image-unsafe", 10: "ocpv-wrong-address", 11: "ocpv-disk-decompress-failed", 3: "ocpv-fetch-failed"}
	for code, want := range cases {
		st := OCPVStatus{OVAStatus{Done: true, ExitCode: code, Tail: "x"}}
		if got := help.CodeOf(st.Err()); got != want {
			t.Errorf("exit %d: %s, want %s", code, got, want)
		}
	}
	if (OCPVStatus{OVAStatus{Done: true}}).Err() != nil || (OCPVStatus{OVAStatus{ExitCode: 4}}).Err() != nil {
		t.Error("a fetch that is running or finished well has no error")
	}
}

func TestOCPVStatusAndCleanupRunTheirScripts(t *testing.T) {
	s, r := newSession(func(script string) (string, error) {
		if strings.Contains(script, "ocpv.exit") {
			return "exit 0\nprogress done 10 10\ndisk vdb 10\n", nil
		}
		return "", nil
	})
	st, err := s.OCPVStatus(context.Background())
	if err != nil || !st.Done || st.Phase != "done" || len(st.Disks) != 1 {
		t.Fatalf("%v %+v", err, st)
	}
	if err := s.RemoveOCPVFetch(context.Background()); err != nil || !strings.Contains(r.last(), "OCPV_SECRETS") {
		t.Fatalf("%v\n%s", err, r.last())
	}
	s2, _ := newSession(func(string) (string, error) { return "", errors.New("ssh down") })
	if err := s2.RemoveOCPVFetch(context.Background()); err == nil {
		t.Fatal("a failed cleanup must say so")
	}
}
