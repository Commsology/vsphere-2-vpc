package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/pkgmirror"
)

// fetchFakeAptGet stands in for apt-get in bm-driver-fetch.sh. FAKE_URIS is what --print-uris prints, one package a line;
// --download-only writes each of those files into the archives folder it was given. Every call is logged.
const fetchFakeAptGet = `#!/bin/sh
echo "apt-get $*" >> "$FAKE_LOG"
arch=
for a; do case "$a" in Dir::Cache::archives=*) arch=${a#*=} ;; Dir::State::status=*) cp "${a#*=}" "$FAKE_LOG.status" ;; esac; done
# FAKE_REQUIRE is the names an install must carry for apt to accept it, as on a guest whose dpkg status is inconsistent:
# without all of them apt explains itself on standard output (each missing name as a Depends line) and fails.
need() {
  miss=
  for r in $FAKE_REQUIRE; do case " $* " in *" $r "*) ;; *) miss="$miss $r" ;; esac; done
  [ -z "$miss" ] && return 0
  echo "The following packages have unmet dependencies:"
  for m in $miss; do echo " linux-modules-extra-6.8.0-139-generic : Depends: $m (>= 1) but it is not going to be installed"; done
  echo "E: Unmet dependencies. Try 'apt --fix-broken install' with no packages (or specify a solution)." >&2
  return 1
}
case "$*" in
*" update")
  [ -z "$FAKE_APT_FAIL" ] || exit 100
  # apt cannot verify a source whose signed-by key is missing
  for a; do case "$a" in Dir::Etc::sourcelist=*) d=$(dirname "${a#*=}") ;; esac; done
  { echo "--update"; cat "$d/sources.list" "$d"/sources.list.d/* 2>/dev/null; } >> "$FAKE_LOG.src"
  if [ -n "$FAKE_MIRROR_UPDATE_FAIL" ] && cat "$d/sources.list" "$d"/sources.list.d/* 2>/dev/null | grep -q mirrors.adn; then exit 100; fi
  for k in $(cat "$d/sources.list" "$d"/sources.list.d/* 2>/dev/null | sed -n -e 's/.*signed-by=\([^] ]*\).*/\1/p' -e 's/^Signed-By: *//p'); do
    [ -f "$k" ] || { echo "missing key $k" >> "$FAKE_LOG"; exit 100; }
  done ;;
*" -s "*)
  printf '%s\n' $FAKE_REPAIR | while read -r r; do [ -z "$r" ] || echo "Inst $r [1.0] (1.1 Ubuntu:24.04/noble-updates [amd64])"; done ;;
*--print-uris*)
  need "$@" || exit 100
  [ -z "$FAKE_PLAN_OUT" ] || printf '%b\n' "$FAKE_PLAN_OUT"
  [ -z "$FAKE_PLAN_ERR" ] || printf '%b\n' "$FAKE_PLAN_ERR" >&2
  [ -z "$FAKE_PLAN_OUT$FAKE_PLAN_ERR" ] || exit 100
  printf '%s\n' "$FAKE_URIS" | grep . ;;
*--download-only*)
  need "$@" || exit 100
  [ -z "$FAKE_DL_FAIL" ] || exit 100
  for a; do case "$a" in Dir::Etc::sourcelist=*) d=$(dirname "${a#*=}") ;; esac; done
  # a download that timed out leaves what it fetched in partial/; apt resumes from it
  if [ -n "$FAKE_DL_TIMEOUT" ] || { [ -n "$FAKE_DL_TIMEOUT_ONCE" ] && [ ! -f "$FAKE_LOG.dl" ]; }; then
    touch "$FAKE_LOG.dl"; printf 'half' > "$arch/partial/half.deb"; exit 124
  fi
  [ ! -f "$arch/partial/half.deb" ] || echo "resumed partial" >> "$FAKE_LOG.resume"
  if [ -n "$FAKE_MIRROR_DL_FAIL" ] && cat "$d/sources.list" "$d"/sources.list.d/* 2>/dev/null | grep -q mirrors.adn; then exit 100; fi
  printf '%s\n' "$FAKE_URIS" | awk 'NF {print $2}' | while read -r f; do printf 'deb' > "$arch/$f"; done ;;
esac
exit 0
`

// fakeTimeout logs the limit and runs the command, as timeout does when the command ends in time.
const fakeTimeout = `#!/bin/sh
echo "timeout $1 $2" >> "$FAKE_LOG"
shift
exec "$@"
`

// fetchFakeCurl stands in for the mirror reachability check: it succeeds only when FAKE_MIRROR_UP is set.
const fetchFakeCurl = `#!/bin/sh
echo "curl $*" >> "$FAKE_LOG.curl"
[ -n "$FAKE_MIRROR_UP" ]
`

const guestStatus = "Package: linux-image-6.8.0-139-generic\nStatus: install ok installed\nVersion: 6.8.0-139.149\n\n"

func uri(file string, size int) string {
	return "'http://mirror.example/pool/" + file + "' " + file + " " + itoa(size) + " SHA256:00"
}

type fetchRun struct {
	out, log, logPath, cache, aptDir string
}

// runFetch runs bm-driver-fetch.sh on a guest whose root holds files, with the tree the control side sends.
func runFetch(t *testing.T, files map[string]string, env ...string) fetchRun {
	t.Helper()
	return runFetchTree(t, map[string][]byte{"etc/apt/sources.list": []byte("deb http://archive.ubuntu.com/ubuntu noble main\n"), "usr/share/keyrings/k.gpg": []byte("k")}, files, env...)
}

func runFetchTree(t *testing.T, sent map[string][]byte, files map[string]string, env ...string) fetchRun {
	t.Helper()
	all := map[string]string{"var/lib/dpkg/status": guestStatus}
	for k, v := range files {
		all[k] = v
	}
	f := newBMFixture(t, "gpt", goodESP, all)
	bin := filepath.Join(f.dir, "bin")
	writeStub(filepath.Join(bin, "apt-get"), []byte(fetchFakeAptGet), 0o755)
	writeStub(filepath.Join(bin, "timeout"), []byte(fakeTimeout), 0o755)
	writeStub(filepath.Join(bin, "curl"), []byte(fetchFakeCurl), 0o755)
	tree, err := packTree(sent)
	if err != nil {
		t.Fatal(err)
	}
	return runFetchPacked(t, f, tree, env...)
}

func runFetchPacked(t *testing.T, f *bmFixture, tree string, env ...string) fetchRun {
	t.Helper()
	script, _ := mirrorScript("bm-driver-fetch.sh")
	r := fetchRun{cache: filepath.Join(f.dir, "cache"), aptDir: filepath.Join(f.dir, "apt")}
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(append(f.env, "DEVS="+f.device, "CACHE="+r.cache, "APT_DIR="+r.aptDir), env...)
	cmd.Stdin = strings.NewReader(tree)
	o, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s\nlog:\n%s", err, o, f.logText(t))
	}
	r.out, r.log, r.logPath = string(o), f.logText(t), f.log
	if strings.Contains(r.log, "NOT-READ-ONLY") || strings.Contains(r.log, "WRITE-OR-UNKNOWN") {
		t.Fatalf("the script wrote to the guest or used an unknown command:\n%s", r.log)
	}
	return r
}

func cached(t *testing.T, dir string) []string {
	t.Helper()
	e, _ := os.ReadDir(dir)
	var n []string
	for _, x := range e {
		n = append(n, x.Name())
	}
	return n
}

const extra = "linux-modules-extra-6.8.0-139-generic_6.8.0-139.149_amd64.deb"
const regdb = "wireless-regdb_2024.07.04-0ubuntu1~24.04.1_all.deb"

func TestFetchSameKernelPackageIntoTheCacheAgainstTheGuestsInstalledPackages(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"FAKE_URIS="+uri(extra, 1000)+"\n"+uri(regdb, 10))
	for _, want := range []string{"deb " + extra + " linux-modules-extra-6.8.0-139-generic 6.8.0-139.149\n", "deb " + regdb + " wireless-regdb 2024.07.04-0ubuntu1~24.04.1\n"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("output lacks %q:\n%s", want, r.out)
		}
	}
	if got := cached(t, r.cache); len(got) != 2 {
		t.Errorf("cache holds %v", got)
	}
	// apt worked out what to fetch against what the guest has installed, not against an empty system.
	if readOr(r.logPath+".status") != guestStatus {
		t.Errorf("apt was not given the guest's dpkg status: %q", readOr(r.logPath+".status"))
	}
	calls := 0
	for _, l := range strings.Split(r.log, "\n") {
		if !strings.HasPrefix(l, "apt-get") {
			continue
		}
		calls++
		for _, want := range []string{"Dir::State=" + r.aptDir, "Dir::Etc::sourcelist=" + r.aptDir, "Dir::Etc::trusted=/dev/null", "Dir::Etc::preferences=/dev/null",
			"APT::Get::AllowUnauthenticated=false", "Acquire::AllowInsecureRepositories=false", "Acquire::AllowDowngradeToInsecureRepositories=false",
			"Acquire::http::AllowRedirect=false", "APT::Install-Recommends=false"} {
			if !strings.Contains(l, want) {
				t.Errorf("apt call lacks %q: %s", want, l)
			}
		}
		if strings.Contains(l, "AllowUnauthenticated=true") || strings.Contains(l, "trusted=yes") {
			t.Errorf("apt call accepts unsigned packages: %s", l)
		}
	}
	if calls != 4 || strings.Count(r.log, "timeout ") != 4 {
		t.Errorf("want update, the repair set, print-uris and download, each under a time limit:\n%s", r.log)
	}
	if _, err := os.Stat(r.aptDir); err == nil {
		t.Error("the private apt directory was left behind")
	}
}

const bpoImage = "linux-image-6.12.95+bpo-amd64_6.12.95-1~bpo12+1_amd64.deb"
const bpoMeta = "linux-image-amd64_6.12.95-1~bpo12+1_amd64.deb"

func debianFetch(t *testing.T, mode string, uris string, env ...string) fetchRun {
	return runFetch(t, nil, append([]string{"PKGS=linux-image-amd64@backports", "NIC_DRIVER=" + mode, "KERNEL=6.1.0-56-cloud-amd64",
		"FAKE_APT_linux_image_amd64=bookworm-backports", "FAKE_URIS=" + uris}, env...)...)
}

func TestFetchNewerKernelFromTheNamedSuiteWhenAllowed(t *testing.T) {
	t.Parallel()
	r := debianFetch(t, "newer-kernel", uri(bpoImage, 100)+"\n"+uri(bpoMeta, 1))
	if !strings.Contains(r.out, "deb "+bpoImage+" linux-image-6.12.95+bpo-amd64 6.12.95-1~bpo12+1\n") || strings.Contains(r.out, "fetch-failed") {
		t.Errorf("%s", r.out)
	}
	if !strings.Contains(r.log, "-t bookworm-backports") {
		t.Errorf("backports has a low priority, so the suite must be the target release:\n%s", r.log)
	}
}

func TestFetchRefusesANewerKernelUnlessAllowed(t *testing.T) {
	t.Parallel()
	r := debianFetch(t, "same-kernel", uri(bpoImage, 100)+"\n"+uri(bpoMeta, 1))
	if !strings.Contains(r.out, "fetch-failed ") || !strings.Contains(r.out, "6.12.95+bpo-amd64") || strings.Contains(r.out, "deb ") {
		t.Errorf("%s", r.out)
	}
	if strings.Contains(r.log, "--download-only") || len(cached(t, r.cache)) != 0 {
		t.Error("a newer kernel was downloaded under same-kernel")
	}
}

func TestFetchNewerKernelModeNeedsANewerKernel(t *testing.T) {
	t.Parallel()
	r := debianFetch(t, "newer-kernel", uri(bpoMeta, 1))
	if !strings.Contains(r.out, "fetch-failed ") || strings.Contains(r.out, "deb ") {
		t.Errorf("%s", r.out)
	}
}

func TestFetchStopsOverTheSizeLimitBeforeDownloading(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"FAKE_URIS="+uri(extra, 600)+"\n"+uri(regdb, 600), "MAX_BYTES=1000")
	if !strings.Contains(r.out, "fetch-failed ") || strings.Contains(r.log, "--download-only") {
		t.Errorf("%s\n%s", r.out, r.log)
	}
}

func TestFetchFailsClearly(t *testing.T) {
	t.Parallel()
	base := []string{"PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic"}
	for name, c := range map[string]struct {
		files map[string]string
		env   []string
	}{
		"package lists not read": {nil, []string{"FAKE_APT_FAIL=1", "FAKE_URIS=" + uri(extra, 1)}},
		"download failed":        {nil, []string{"FAKE_DL_FAIL=1", "FAKE_URIS=" + uri(extra, 1)}},
		"nothing to add":         {nil, []string{"FAKE_URIS="}},
		"unsafe file name":       {nil, []string{"FAKE_URIS='http://x/a' ../evil.deb 1 SHA256:0"}},
		"no dpkg status":         {map[string]string{"var/lib/dpkg/status": ""}, []string{"FAKE_URIS=" + uri(extra, 1)}},
		"dpkg status too large":  {nil, []string{"STATUS_MAX=5", "FAKE_URIS=" + uri(extra, 1)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runFetch(t, c.files, append(base, c.env...)...)
			if !strings.Contains(r.out, "fetch-failed ") || strings.Contains(r.out, "deb ") {
				t.Errorf("%s: %s", name, r.out)
			}
			if got := cached(t, r.cache); len(got) != 0 {
				t.Errorf("%s: cache left with %v", name, got)
			}
		})
	}
}

// The cause of an apt failure is in apt's standard error: the failure text carries its last 10 lines, on one line, with
// control characters removed and at most 1 KiB.
func TestFetchFailureCarriesWhatAptSaid(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := 1; i <= 15; i++ {
		lines = append(lines, "noise line "+itoa(i))
	}
	lines = append(lines, "E: Unable to locate package linux-modules-extra-6.8.0-139-generic\\033[31mred\\r")
	r := runFetch(t, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"FAKE_URIS="+uri(extra, 1), "FAKE_PLAN_ERR="+strings.Join(lines, "\\n"))
	if n := strings.Count(strings.TrimSpace(r.out), "\n"); n != 0 || !strings.HasPrefix(r.out, "fetch-failed apt could not work out the packages for") {
		t.Fatalf("want one fetch-failed line: %q", r.out)
	}
	if !strings.Contains(r.out, "E: Unable to locate package linux-modules-extra-6.8.0-139-generic") {
		t.Errorf("apt's last line is missing: %q", r.out)
	}
	if strings.Contains(r.out, "noise line 6") || !strings.Contains(r.out, "noise line 7") {
		t.Errorf("not the last 10 lines: %q", r.out)
	}
	if strings.ContainsAny(strings.TrimSpace(r.out), "\x1b\r\x00") {
		t.Errorf("control characters kept: %q", r.out)
	}
	long := runFetch(t, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"FAKE_URIS="+uri(extra, 1), "FAKE_PLAN_ERR="+strings.Repeat("x", 5000))
	if len(long.out) > 1024+200 {
		t.Errorf("apt's text not capped: %d bytes", len(long.out))
	}
}

// A guest whose dpkg status is inconsistent (caught mid-upgrade) makes apt refuse the install. Naming the packages
// apt would install to repair the status, and the package apt says it will not install, makes it accept.
func TestFetchRepairsAGuestWithBrokenPackageDependencies(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"FAKE_REPAIR=gir1.2-glib-2.0 libdw1t64 libglib2.0-bin", "FAKE_REQUIRE=gir1.2-glib-2.0 libdw1t64 libglib2.0-bin wireless-regdb",
		"FAKE_URIS="+uri(extra, 1000)+"\n"+uri(regdb, 10))
	if strings.Contains(r.out, "fetch-failed") || !strings.Contains(r.out, "deb "+extra) || !strings.Contains(r.out, "deb "+regdb) {
		t.Fatalf("%s\n%s", r.out, r.log)
	}
	var uris, dl []string
	for _, l := range strings.Split(r.log, "\n") {
		switch {
		case strings.Contains(l, "--print-uris"):
			uris = append(uris, l)
		case strings.Contains(l, "--download-only"):
			dl = append(dl, l)
		}
	}
	if len(uris) != 2 || len(dl) != 1 {
		t.Fatalf("want one failed plan, one retry and one download: %d, %d\n%s", len(uris), len(dl), r.log)
	}
	if !strings.Contains(uris[0], "gir1.2-glib-2.0 libdw1t64 libglib2.0-bin") || strings.Contains(uris[0], "wireless-regdb") {
		t.Errorf("the first plan must name the repair set only: %s", uris[0])
	}
	for _, want := range []string{"wireless-regdb", "gir1.2-glib-2.0", "libdw1t64", "libglib2.0-bin"} {
		if !strings.HasSuffix(uris[1], want) && !strings.Contains(uris[1], want+" ") || !strings.Contains(dl[0], want) {
			t.Errorf("%s missing from the retry or the download:\n%s\n%s", want, uris[1], dl[0])
		}
	}
	if strings.SplitN(uris[1], "install", 2)[1] != strings.SplitN(dl[0], "install", 2)[1] {
		t.Errorf("the plan and the download name different packages:\n%s\n%s", uris[1], dl[0])
	}
}

// apt explains an unmet dependency on standard output, so the failure text carries both streams.
func TestFetchFailureCarriesAptsStandardOutput(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"FAKE_URIS="+uri(extra, 1), "FAKE_PLAN_OUT=The following packages have unmet dependencies:\\n x : Depends: libfoo but it is not going to be installed",
		"FAKE_PLAN_ERR=E: Unmet dependencies.")
	if n := strings.Count(strings.TrimSpace(r.out), "\n"); n != 0 || !strings.HasPrefix(r.out, "fetch-failed ") {
		t.Fatalf("want one fetch-failed line: %q", r.out)
	}
	if !strings.Contains(r.out, "Depends: libfoo but it is not going to be installed") || !strings.Contains(r.out, "E: Unmet dependencies.") {
		t.Errorf("the failure lacks what apt said on both streams: %q", r.out)
	}
}

// A package of another kernel version stays refused under same-kernel when it comes in through the repair set.
func TestFetchRepairSetCannotAddAnotherKernel(t *testing.T) {
	t.Parallel()
	other := "linux-image-6.8.0-147-generic_6.8.0-147.157_amd64.deb"
	r := runFetch(t, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"FAKE_REPAIR=linux-image-6.8.0-147-generic", "FAKE_URIS="+uri(extra, 1)+"\n"+uri(other, 1))
	if !strings.Contains(r.out, "fetch-failed ") || !strings.Contains(r.out, "6.8.0-147-generic") || strings.Contains(r.out, "deb ") {
		t.Errorf("%s", r.out)
	}
	if !strings.Contains(r.log, "install linux-modules-extra-6.8.0-139-generic linux-image-6.8.0-147-generic") || strings.Contains(r.log, "--download-only") {
		t.Errorf("the repair set was not named, or a kernel of another version was downloaded:\n%s", r.log)
	}
}

func TestFetchScriptPassesShellcheck(t *testing.T) {
	t.Parallel()
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck is not installed")
	}
	script, _ := mirrorScript("bm-driver-fetch.sh")
	cmd := exec.Command(sc, "-s", "sh", "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s", out)
	}
}

// Ubuntu 24.04 names its key with Signed-By; the filter moves that path to pkgmirror.KeysDir, and the fetch must find the
// key there whatever its own folder is.
func TestFetchFindsTheKeysTheFilterNamed(t *testing.T) {
	t.Parallel()
	guest := map[string][]byte{
		"etc/apt/sources.list.d/ubuntu.sources":         []byte("Types: deb\nURIs: http://archive.ubuntu.com/ubuntu\nSuites: noble\nComponents: main\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n"),
		"usr/share/keyrings/ubuntu-archive-keyring.gpg": []byte("k"),
	}
	res := pkgmirror.Filter("ubuntu", nil, guest, testResolve)
	if res.Kept != 1 {
		t.Fatalf("filter kept %d", res.Kept)
	}
	sent := res.Files
	sent["usr/share/keyrings/ubuntu-archive-keyring.gpg"] = guest["usr/share/keyrings/ubuntu-archive-keyring.gpg"]
	r := runFetchTree(t, sent, nil, "PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic",
		"KEYS_DIR="+pkgmirror.KeysDir, "FAKE_URIS="+uri(extra, 1))
	if strings.Contains(r.out, "fetch-failed") || !strings.Contains(r.out, "deb "+extra) {
		t.Errorf("%s\n%s", r.out, r.log)
	}
}

const ibmMirror = "mirrors.adn.networklayer.com"

var sameKernelEnv = []string{"PKGS=linux-modules-extra-6.8.0-139-generic", "NIC_DRIVER=same-kernel", "KERNEL=6.8.0-139-generic", "FAKE_URIS=" + "'http://m/p/" + extra + "' " + extra + " 1000 SHA256:00"}

func updates(r fetchRun) []string {
	return strings.Split(strings.TrimPrefix(readOr(r.logPath+".src"), "--update\n"), "--update\n")
}

// Ubuntu's public hosts are slow from a worker behind a public gateway (B-21: 0.15 to 0.35 MB/s), so when IBM's own
// mirror answers, apt reads the same suites from it, with the guest's own keys.
func TestFetchPrefersIBMMirrorForUbuntuPublicHosts(t *testing.T) {
	t.Parallel()
	guest := map[string][]byte{
		"etc/apt/sources.list":             []byte("deb [signed-by=" + pkgmirror.KeysDir + "/k.gpg] http://archive.ubuntu.com/ubuntu noble main\ndeb http://security.ubuntu.com/ubuntu noble-security main\ndeb https://de.archive.ubuntu.com/ubuntu/ noble-updates main\ndeb http://ports.ubuntu.com/ubuntu-ports noble main\n"),
		"etc/apt/sources.list.d/x.sources": []byte("Types: deb\nURIs: http://us.archive.ubuntu.com/ubuntu\nSuites: noble\nComponents: main\n"),
		"usr/share/keyrings/k.gpg":         []byte("k"),
	}
	r := runFetchTree(t, guest, nil, append(sameKernelEnv, "FAKE_MIRROR_UP=1", "KEYS_DIR="+pkgmirror.KeysDir)...)
	if strings.Contains(r.out, "fetch-failed") || !strings.Contains(r.out, "deb "+extra) {
		t.Fatalf("%s\n%s", r.out, r.log)
	}
	u := updates(r)
	if len(u) != 1 {
		t.Fatalf("want one update, on the mirror: %q", u)
	}
	for _, want := range []string{"http://" + ibmMirror + "/ubuntu noble main", "http://" + ibmMirror + "/ubuntu noble-security main", "http://" + ibmMirror + "/ubuntu/ noble-updates main", "URIs: http://" + ibmMirror + "/ubuntu\n", "signed-by="} {
		if !strings.Contains(u[0], want) {
			t.Errorf("sources lack %q:\n%s", want, u[0])
		}
	}
	if strings.Contains(u[0], "archive.ubuntu.com") || strings.Contains(u[0], "security.ubuntu.com") || !strings.Contains(u[0], "ports.ubuntu.com/ubuntu-ports") {
		t.Errorf("public hosts left, or ports rewritten:\n%s", u[0])
	}
	if !strings.Contains(readOr(r.logPath+".curl"), "-m") {
		t.Errorf("the mirror was not checked with a time limit: %q", readOr(r.logPath+".curl"))
	}
	for _, l := range strings.Split(r.log, "\n") {
		if strings.HasPrefix(l, "apt-get") && (!strings.Contains(l, "Acquire::http::AllowRedirect=false") || !strings.Contains(l, "Acquire::AllowInsecureRepositories=false")) {
			t.Errorf("apt call lost a safety option: %s", l)
		}
	}
}

func TestFetchPrefersIBMMirrorForDebianHosts(t *testing.T) {
	t.Parallel()
	guest := map[string][]byte{
		"etc/apt/sources.list": []byte("deb http://deb.debian.org/debian bookworm main\ndeb http://deb.debian.org/debian bookworm-updates main\ndeb http://deb.debian.org/debian-security bookworm-security main\ndeb http://security.debian.org/debian-security bookworm-security main\n"),
	}
	r := runFetchTree(t, guest, nil, append(sameKernelEnv, "FAKE_MIRROR_UP=1")...)
	u := updates(r)
	if len(u) != 1 || strings.Contains(u[0], "debian.org") {
		t.Fatalf("%s\n%q", r.out, u)
	}
	for _, want := range []string{"http://" + ibmMirror + "/debian bookworm main", "http://" + ibmMirror + "/debian bookworm-updates main", "http://" + ibmMirror + "/debian-security bookworm-security main"} {
		if !strings.Contains(u[0], want) {
			t.Errorf("sources lack %q:\n%s", want, u[0])
		}
	}
}

func TestFetchUsesGuestSourcesWhenTheMirrorIsUnreachable(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, sameKernelEnv...)
	u := updates(r)
	if strings.Contains(r.out, "fetch-failed") || len(u) != 1 || !strings.Contains(u[0], "http://archive.ubuntu.com/ubuntu noble main") || strings.Contains(u[0], ibmMirror) {
		t.Errorf("%s\n%q", r.out, u)
	}
}

func TestFetchFallsBackToGuestSourcesWhenTheMirrorUpdateFails(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, append(sameKernelEnv, "FAKE_MIRROR_UP=1", "FAKE_MIRROR_UPDATE_FAIL=1")...)
	u := updates(r)
	if strings.Contains(r.out, "fetch-failed") || !strings.Contains(r.out, "deb "+extra) || len(u) != 2 {
		t.Fatalf("%s\n%q", r.out, u)
	}
	if !strings.Contains(u[0], ibmMirror) || !strings.Contains(u[1], "http://archive.ubuntu.com/ubuntu noble main") || strings.Contains(u[1], ibmMirror) {
		t.Errorf("first update must use the mirror, second the guest's own:\n%q", u)
	}
}

func TestFetchFallsBackWhenTheMirrorDownloadFails(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, append(sameKernelEnv, "FAKE_MIRROR_UP=1", "FAKE_MIRROR_DL_FAIL=1")...)
	if strings.Contains(r.out, "fetch-failed") || !strings.Contains(r.out, "deb "+extra) || len(updates(r)) != 2 {
		t.Errorf("%s\n%q", r.out, updates(r))
	}
}

func TestFetchRetriesTheDownloadOnceAndResumesFromPartial(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, append(sameKernelEnv, "FAKE_DL_TIMEOUT_ONCE=1")...)
	if strings.Contains(r.out, "fetch-failed") || !strings.Contains(r.out, "deb "+extra) {
		t.Fatalf("%s\n%s", r.out, r.log)
	}
	if n := strings.Count(r.log, "--download-only"); n != 2 {
		t.Errorf("want the download tried twice, got %d", n)
	}
	if readOr(r.logPath+".resume") == "" {
		t.Error("the retry did not find the first try's partial download")
	}
	if got := cached(t, r.cache); len(got) != 1 || got[0] != extra {
		t.Errorf("cache holds %v", got)
	}
}

func TestFetchKeepsPartialDownloadsWhenOnlyTheDownloadTimedOutAndSaysWhichMirror(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, append(sameKernelEnv, "FAKE_DL_TIMEOUT=1", "FAKE_MIRROR_UP=1")...)
	if !strings.HasPrefix(r.out, "fetch-failed ") || strings.Count(strings.TrimSpace(r.out), "\n") != 0 {
		t.Fatalf("%q", r.out)
	}
	for _, want := range []string{"timed out", ibmMirror, "guest's own sources"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("failure lacks %q: %q", want, r.out)
		}
	}
	if _, err := os.Stat(filepath.Join(r.cache, "partial", "half.deb")); err != nil {
		t.Errorf("the partial download was emptied: %v", err)
	}
	if n := strings.Count(r.log, "--download-only"); n != 4 {
		t.Errorf("want two tries on the mirror and two on the guest's sources, got %d", n)
	}
}

func TestFetchFailureSaysTheMirrorAndFallbackWhenBothUpdatesFail(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, append(sameKernelEnv, "FAKE_MIRROR_UP=1", "FAKE_APT_FAIL=1")...)
	if !strings.HasPrefix(r.out, "fetch-failed ") || !strings.Contains(r.out, ibmMirror) || !strings.Contains(r.out, "guest's own sources") {
		t.Errorf("%q", r.out)
	}
	if got := cached(t, r.cache); len(got) != 0 {
		t.Errorf("cache left with %v", got)
	}
}

func TestFetchLeavesOtherSourcesAlone(t *testing.T) {
	t.Parallel()
	guest := map[string][]byte{"etc/apt/sources.list": []byte("deb http://mirror.example/ubuntu noble main\ndeb http://ports.ubuntu.com/ubuntu-ports noble main\n")}
	r := runFetchTree(t, guest, nil, append(sameKernelEnv, "FAKE_MIRROR_UP=1")...)
	u := updates(r)
	if len(u) != 1 || strings.Contains(u[0], ibmMirror) || !strings.Contains(u[0], "http://mirror.example/ubuntu noble main") {
		t.Errorf("%q", u)
	}
	if readOr(r.logPath+".curl") != "" {
		t.Errorf("the mirror was checked though no source uses a public host: %q", readOr(r.logPath+".curl"))
	}
}

func tarOf(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for n, c := range files {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(c))
	}
	_ = tw.Close()
	_ = gz.Close()
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// A source file whose name has a space or a glob character is skipped: it is never expanded, rewritten or read by apt.
func TestFetchSkipsSourceFilesWithUnsafeNames(t *testing.T) {
	t.Parallel()
	f := newBMFixture(t, "gpt", goodESP, map[string]string{"var/lib/dpkg/status": guestStatus})
	bin := filepath.Join(f.dir, "bin")
	writeStub(filepath.Join(bin, "apt-get"), []byte(fetchFakeAptGet), 0o755)
	writeStub(filepath.Join(bin, "timeout"), []byte(fakeTimeout), 0o755)
	writeStub(filepath.Join(bin, "curl"), []byte(fetchFakeCurl), 0o755)
	tree := tarOf(t, map[string]string{
		"sources.list":             "# none\n",
		"sources.list.d/good.list": "deb http://archive.ubuntu.com/ubuntu noble main\n",
		"sources.list.d/a b.list":  "deb http://a-space.example/x noble main\n",
		"sources.list.d/g*.list":   "deb http://a-glob.example/x noble main\n",
		"sources.list.d/q?.list":   "deb http://a-query.example/x noble main\n",
	})
	r := runFetchPacked(t, f, tree, append(sameKernelEnv, "FAKE_MIRROR_UP=1")...)
	u := updates(r)
	if strings.Contains(r.out, "fetch-failed") || len(u) != 1 {
		t.Fatalf("%s\n%q", r.out, u)
	}
	if !strings.Contains(u[0], "http://"+ibmMirror+"/ubuntu noble main") || strings.Contains(u[0], "a-space") || strings.Contains(u[0], "a-glob") || strings.Contains(u[0], "a-query") {
		t.Errorf("an unsafe-named file was used, or the good one was not rewritten:\n%s", u[0])
	}
}

func TestFetchSetsCheckValidUntilExplicitly(t *testing.T) {
	t.Parallel()
	r := runFetch(t, nil, sameKernelEnv...)
	if !strings.Contains(r.log, "Acquire::Check-Valid-Until=true") {
		t.Errorf("apt was not told to check Valid-Until:\n%s", r.log)
	}
}
