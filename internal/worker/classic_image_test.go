package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const imgTokenGo = "iam-token-marker-9"

func imageFetch() ClassicImageFetch {
	return ClassicImageFetch{Host: "s3.direct.eu-de.cloud-object-storage.appdomain.cloud", Bucket: "v2v-move-1", Key: "v2v-move-1-0.vhd",
		Target: "vdb", ObjectBytes: 3000, DiskBytes: 4096, Token: imgTokenGo}
}

func TestStartClassicImageFetchSendsTheTokenOnStandardInputAndNoneInTheScript(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	if err := s.StartClassicImageFetch(context.Background(), imageFetch()); err != nil {
		t.Fatal(err)
	}
	script := r.last()
	for _, leak := range []string{imgTokenGo, b64(imgTokenGo)} {
		if strings.Contains(script, leak) {
			t.Fatalf("the script text, which is part of the command line, shows %q", leak)
		}
	}
	for _, want := range []string{"TARGET='vdb'", "HOST='s3.direct.eu-de.cloud-object-storage.appdomain.cloud'", "BUCKET='v2v-move-1'", "KEY='v2v-move-1-0.vhd'", "OBJECT_BYTES='3000'", "DISK_BYTES='4096'"} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %s:\n%s", want, script[:min(len(script), 600)])
		}
	}
	if in := r.inputs[len(r.inputs)-1]; in != "TOKEN "+b64(imgTokenGo)+"\n" {
		t.Fatalf("standard input %q", in)
	}
}

func TestStartClassicImageFetchRefusesUnsafeValuesAndNeverEchoesTheToken(t *testing.T) {
	bad := map[string]func(*ClassicImageFetch){
		"target":      func(f *ClassicImageFetch) { f.Target = "../vdb" },
		"host":        func(f *ClassicImageFetch) { f.Host = "evil.example/x" },
		"host spaces": func(f *ClassicImageFetch) { f.Host = "a b" },
		"bucket":      func(f *ClassicImageFetch) { f.Bucket = "B;x" },
		"key dots":    func(f *ClassicImageFetch) { f.Key = "../a.vhd" },
		"key space":   func(f *ClassicImageFetch) { f.Key = "a b.vhd" },
		"no disk":     func(f *ClassicImageFetch) { f.DiskBytes = 0 },
		"no object":   func(f *ClassicImageFetch) { f.ObjectBytes = -1 },
		"empty token": func(f *ClassicImageFetch) { f.Token = "" },
		"newline":     func(f *ClassicImageFetch) { f.Token = "a\nb" },
		"space token": func(f *ClassicImageFetch) { f.Token = "a b" },
	}
	for name, mod := range bad {
		s, r := newSession(func(string) (string, error) { return "started\n", nil })
		f := imageFetch()
		mod(&f)
		err := s.StartClassicImageFetch(context.Background(), f)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if len(r.inputs) != 0 || len(r.scripts) != 0 {
			t.Errorf("%s: something was sent", name)
		}
		if strings.Contains(err.Error(), imgTokenGo) {
			t.Errorf("%s: the error shows the token: %v", name, err)
		}
	}
}

func TestClassicStatusErrNamesAFailedDownloadAndASizeThatDiffers(t *testing.T) {
	for code, want := range map[int]string{4: "classic-image-download-failed", 9: "classic-image-size-differs", 5: "classic-source-unreadable", 6: "classic-disk-write-failed", 7: "classic-disk-too-large", 3: "classic-fetch-failed"} {
		st := ClassicStatus{OVAStatus{Done: true, ExitCode: code, Tail: "x"}}
		if got := help.CodeOf(st.Err()); got != want {
			t.Errorf("exit %d: %s, want %s", code, got, want)
		}
	}
}
