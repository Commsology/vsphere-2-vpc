package worker

import (
	"strings"
	"testing"
)

// hangTimeout stands in for timeout: it logs the limit, and ends an apt-get update with 124, as timeout does when the
// limit passes. FAKE_HANG is all (every update hangs) or mirror (only an update whose sources name IBM's mirror).
const hangTimeout = `#!/bin/sh
echo "timeout $1 $2" >> "$FAKE_LOG"
shift
if [ "$1" = apt-get ]; then
  case "$*" in
  *" update")
    hang=
    case "$FAKE_HANG" in
    all) hang=1 ;;
    mirror)
      for a; do case "$a" in Dir::Etc::sourcelist=*) s=${a#*=} ;; esac; done
      grep -q mirrors.adn "$s" && hang=1 ;;
    esac
    [ -z "$hang" ] || exit 124 ;;
  esac
fi
exec "$@"
`

func probeUpdates(r fetchRun) []string {
	return strings.Split(strings.TrimPrefix(readOr(r.logPath+".src"), "--update\n"), "--update\n")
}

func ubuntuProbeTree() map[string][]byte {
	return map[string][]byte{
		"etc/apt/sources.list":             []byte("deb http://archive.ubuntu.com/ubuntu noble main\ndeb http://security.ubuntu.com/ubuntu noble-security main\ndeb http://ports.ubuntu.com/ubuntu-ports noble main\n"),
		"etc/apt/sources.list.d/x.sources": []byte("Types: deb\nURIs: http://us.archive.ubuntu.com/ubuntu\nSuites: noble\nComponents: main\n"),
		"usr/share/keyrings/k.gpg":         []byte("k"),
	}
}

const probePkg = "linux-modules-extra-6.8.0-139-generic"

var probeAvail = "FAKE_APT_linux_modules_extra_6_8_0_139_generic=noble"

func TestProbeAsksIBMMirrorWhenItAnswers(t *testing.T) {
	t.Parallel()
	r := runProbeOn(t, ubuntuProbeTree(), probePkg, "FAKE_MIRROR_UP=1", probeAvail)
	if !strings.Contains(r.out, "pkg "+probePkg+" yes") || strings.Contains(r.out, "probe-failed") {
		t.Fatalf("%s", r.out)
	}
	u := probeUpdates(r)
	if len(u) != 1 {
		t.Fatalf("want one update, on the mirror: %q", u)
	}
	for _, want := range []string{"http://" + ibmMirror + "/ubuntu noble main", "http://" + ibmMirror + "/ubuntu noble-security main", "URIs: http://" + ibmMirror + "/ubuntu\n"} {
		if !strings.Contains(u[0], want) {
			t.Errorf("sources lack %q:\n%s", want, u[0])
		}
	}
	if strings.Contains(u[0], "archive.ubuntu.com") || strings.Contains(u[0], "security.ubuntu.com") || !strings.Contains(u[0], "ports.ubuntu.com/ubuntu-ports") {
		t.Errorf("public hosts left, or ports rewritten:\n%s", u[0])
	}
	if !strings.Contains(readOr(r.logPath+".curl"), "-m") {
		t.Errorf("the mirror was not checked with a time limit")
	}
	for _, l := range strings.Split(r.log, "\n") {
		if strings.HasPrefix(l, "apt-get") && (!strings.Contains(l, "Acquire::http::AllowRedirect=false") || !strings.Contains(l, "Acquire::AllowInsecureRepositories=false") || !strings.Contains(l, "AllowUnauthenticated=false")) {
			t.Errorf("apt call lost a safety option: %s", l)
		}
	}
}

func TestProbeAsksIBMMirrorForDebianHosts(t *testing.T) {
	t.Parallel()
	tree := map[string][]byte{"etc/apt/sources.list": []byte("deb http://deb.debian.org/debian bookworm main\ndeb http://deb.debian.org/debian-security bookworm-security main\ndeb http://security.debian.org/debian-security bookworm-security main\n")}
	r := runProbeOn(t, tree, probePkg, "FAKE_MIRROR_UP=1", probeAvail)
	u := probeUpdates(r)
	if len(u) != 1 || strings.Contains(u[0], "debian.org") || !strings.Contains(u[0], "http://"+ibmMirror+"/debian bookworm main") || !strings.Contains(u[0], "http://"+ibmMirror+"/debian-security bookworm-security main") {
		t.Errorf("%q", u)
	}
}

func TestProbeUsesGuestSourcesWhenTheMirrorIsUnreachable(t *testing.T) {
	t.Parallel()
	r := runProbeOn(t, ubuntuProbeTree(), probePkg, probeAvail)
	u := probeUpdates(r)
	if !strings.Contains(r.out, "pkg "+probePkg+" yes") || len(u) != 1 || !strings.Contains(u[0], "http://archive.ubuntu.com/ubuntu noble main") || strings.Contains(u[0], ibmMirror) {
		t.Errorf("%s\n%q", r.out, u)
	}
}

func TestProbeFallsBackToGuestSourcesWhenTheMirrorUpdateFails(t *testing.T) {
	t.Parallel()
	r := runProbeOn(t, ubuntuProbeTree(), probePkg, "FAKE_MIRROR_UP=1", "FAKE_MIRROR_UPDATE_FAIL=1", probeAvail)
	u := probeUpdates(r)
	if !strings.Contains(r.out, "pkg "+probePkg+" yes") || strings.Contains(r.out, "probe-failed") || len(u) != 2 {
		t.Fatalf("%s\n%q", r.out, u)
	}
	if !strings.Contains(u[0], ibmMirror) || !strings.Contains(u[1], "http://archive.ubuntu.com/ubuntu noble main") || strings.Contains(u[1], ibmMirror) {
		t.Errorf("first update must use the mirror, second the guest's own:\n%q", u)
	}
}

func TestProbeSaysTheMirrorAndFallbackWhenBothUpdatesFail(t *testing.T) {
	t.Parallel()
	r := runProbeOn(t, ubuntuProbeTree(), probePkg, "FAKE_MIRROR_UP=1", "FAKE_APT_FAIL=1", probeAvail)
	if !strings.Contains(r.out, "probe-failed ") || !strings.Contains(r.out, ibmMirror) || !strings.Contains(r.out, "guest's own sources") || !strings.Contains(r.out, "pkg "+probePkg+" no") {
		t.Errorf("%q", r.out)
	}
}

func TestProbeLimitsEachUpdateAndSaysWhenItTimedOut(t *testing.T) {
	t.Parallel()
	r := runProbeOn(t, ubuntuProbeTree(), probePkg, probeAvail)
	if !strings.Contains(r.log, "timeout 600 apt-get") {
		t.Errorf("the update has no default limit of 600 seconds:\n%s", r.log)
	}

	hang := func(env ...string) fetchRun {
		f := newBMFixture(t, "gpt", nil, nil)
		probeStubs(f, hangTimeout)
		b64, err := packTree(ubuntuProbeTree())
		if err != nil {
			t.Fatal(err)
		}
		return runProbeIn(t, f, b64, probePkg, append([]string{"FETCH_SECONDS=7", probeAvail}, env...)...)
	}
	r = hang("FAKE_HANG=all")
	if !strings.Contains(r.log, "timeout 7 apt-get") || !strings.Contains(r.out, "probe-failed ") || !strings.Contains(r.out, "timed out after 7 seconds") || !strings.Contains(r.out, "pkg "+probePkg+" no") || strings.Contains(r.out, ibmMirror) {
		t.Errorf("%q\n%s", r.out, r.log)
	}
	r = hang("FAKE_HANG=all", "FAKE_MIRROR_UP=1")
	if !strings.Contains(r.out, "probe-failed ") || !strings.Contains(r.out, "timed out after 7 seconds") || !strings.Contains(r.out, ibmMirror) || !strings.Contains(r.out, "guest's own sources") || strings.Count(r.log, "timeout 7 apt-get") != 2 {
		t.Errorf("%q\n%s", r.out, r.log)
	}
	r = hang("FAKE_HANG=mirror", "FAKE_MIRROR_UP=1")
	if strings.Contains(r.out, "probe-failed") || !strings.Contains(r.out, "pkg "+probePkg+" yes") {
		t.Errorf("a hang on the mirror did not fall back to the guest's sources: %q", r.out)
	}
}

func TestProbeSkipsSourceFilesWithUnsafeNames(t *testing.T) {
	t.Parallel()
	tree := tarOf(t, map[string]string{
		"sources.list":             "# none\n",
		"sources.list.d/good.list": "deb http://archive.ubuntu.com/ubuntu noble main\n",
		"sources.list.d/a b.list":  "deb http://a-space.example/x noble main\n",
		"sources.list.d/g*.list":   "deb http://a-glob.example/x noble main\n",
	})
	f := newBMFixture(t, "gpt", nil, nil)
	probeStubs(f, fakeTimeout)
	r := runProbeIn(t, f, tree, probePkg, "FAKE_MIRROR_UP=1", probeAvail)
	u := probeUpdates(r)
	if len(u) != 1 || !strings.Contains(u[0], "http://"+ibmMirror+"/ubuntu noble main") || strings.Contains(u[0], "a-space") || strings.Contains(u[0], "a-glob") {
		t.Errorf("an unsafe-named file was used, or the good one was not rewritten:\n%q", u)
	}
}

func TestProbeReportsAProbeFailureToTheCheck(t *testing.T) {
	t.Parallel()
	facts, err := ParseBareMetalFacts("efi none\nprobe-failed apt could not read it\npkg a yes\n")
	if err != nil {
		t.Fatal(err)
	}
	if facts.PackagesReason != "apt could not read it" || !facts.PackageAvailable["a"] {
		t.Errorf("%+v", facts)
	}
}
