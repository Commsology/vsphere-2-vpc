package deploy

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeIBMCloud answers the calls of build.sh from state in $FAKE_DIR and logs every call, one line each, to
// $FAKE_DIR/calls. A status list such as "starting,running,stopped" is served one entry per call; the last entry
// repeats. It never reaches IBM Cloud.
const fakeIBMCloud = `#!/usr/bin/env bash
echo "$*" >> "$FAKE_DIR/calls"
echo "home=${IBMCLOUD_HOME:-} key=${IBMCLOUD_API_KEY:+set}" >> "$FAKE_DIR/env"
[ "$1" = login ] || [ "$1" = target ] || [ "$1" = plugin ] || [ "$1" = version ] || [ -f "$FAKE_DIR/logged-in" ] || { echo "FAKE: not logged in" >&2; exit 1; }
next() { # next <state file> <comma list>
  local f="$FAKE_DIR/$1" n=0
  [ -f "$f" ] && n=$(cat "$f")
  echo $((n + 1)) > "$f"
  IFS=, read -r -a a <<< "$2"
  [ "$n" -lt "${#a[@]}" ] || n=$((${#a[@]} - 1))
  echo "${a[$n]}"
}
case "$1 $2" in
"login "*) [ -n "${IBMCLOUD_API_KEY:-}" ] || exit 1; touch "$FAKE_DIR/logged-in" ;;
"target -r") echo "$3" > "$FAKE_DIR/target-region"; echo "$5" > "$FAKE_DIR/target-group" ;;
"target --output")
  echo "{\"region\":{\"name\":\"${FAKE_TARGET_REGION:-$(cat "$FAKE_DIR/target-region")}\"},\"resource_group\":{\"name\":\"$(cat "$FAKE_DIR/target-group")\"}}" ;;
"plugin "*) ;;
"is images")
  case "$*" in
  *private*) if [ -n "${FAKE_EXISTING_IMAGE:-}" ]; then echo "[{\"name\":\"$FAKE_EXISTING_IMAGE\"}]"; else echo '[{"name":"other-image"}]'; fi ;;
  *) echo '[{"name":"ibm-ubuntu-24-04-1-minimal-amd64-1","status":"available"},{"name":"ibm-ubuntu-24-04-3-minimal-amd64-2","status":"available"},{"name":"ibm-ubuntu-24-04-4-minimal-amd64-1","status":"deprecated"},{"name":"ibm-ubuntu-22-04-5-minimal-amd64-1","status":"available"},{"name":"ibm-ubuntu-24-04-9-server-amd64-1","status":"available"}]' ;;
  esac ;;
"is subnet") echo '{"zone":{"name":"eu-de-3"}}' ;;
"is instance-create")
  for a in "$@"; do case "$a" in @*) cp "${a#@}" "$FAKE_DIR/user-data.yaml" ;; esac; done
  echo '{"id":"vsi-1","crn":"crn:vsi-1"}' ;;
"is instance")
  s=$(next vsi-n "${FAKE_VSI_STATUSES:-starting,running,stopped}")
  echo "{\"id\":\"vsi-1\",\"status\":\"$s\",\"boot_volume_attachment\":{\"volume\":{\"id\":\"vol-1\"}}}" ;;
"is image-create")
  n=$(next create-n "${FAKE_IMAGE_CREATE_ATTEMPTS:-ok}")
  if [ "$n" = busy ]; then echo "volume is busy" >&2; exit 1; fi
  echo '{"id":"img-1","crn":"crn:img-1","status":"pending"}' ;;
"is image")
  s=$(next img-n "${FAKE_IMAGE_STATUSES:-pending,available}")
  echo "served image $s" >> "$FAKE_DIR/calls"
  echo "{\"id\":\"img-1\",\"status\":\"$s\"}" ;;
"is instance-delete") ;;
"resource tag-attach") ;;
*) echo "fake ibmcloud: unexpected call: $*" >&2; exit 9 ;;
esac
`

type buildRun struct {
	dir   string
	calls []string
	out   string
	err   string
	code  int
}

func runBuild(t *testing.T, env []string, args ...string) buildRun {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ibmcloud"), []byte(fakeIBMCloud), 0o755); err != nil {
		t.Fatal(err)
	}
	// A sleep that returns at once, so a timeout test does not wait.
	if err := os.WriteFile(filepath.Join(bin, "sleep"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "operator-home")
	if err := os.MkdirAll(filepath.Join(home, ".bluemix"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".bluemix", "config.json"), []byte("operator target"), 0o644); err != nil {
		t.Fatal(err)
	}
	env = append([]string{"IBMCLOUD_HOME=" + home, "IBMCLOUD_API_KEY=test-key-value"}, env...)
	full := []string{"--region", "eu-de", "--resource-group", "vsphere-2-vpc-rg", "--zone", "eu-de-3", "--subnet", "build-subnet",
		"--vpc", "v2v-vpc", "--ssh-key", "v2v-key", "--name-prefix", "v2v-t4", "--tag", "project:vsphere-2-vpc"}
	full = append(full, args...)
	cmd := exec.Command("bash", append([]string{"worker-image/build.sh"}, full...)...)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FAKE_DIR=" + dir}, env...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	r := buildRun{dir: dir, out: stdout.String(), err: stderr.String()}
	if ee, ok := err.(*exec.ExitError); ok {
		r.code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "calls")); err == nil {
		r.calls = strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	return r
}

func (r buildRun) index(prefix string) int {
	for i, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func (r buildRun) lastIndex(prefix string) int {
	n := -1
	for i, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			n = i
		}
	}
	return n
}

func TestBuildScriptNamesTagsAndPlacesEverything(t *testing.T) {
	r := runBuild(t, nil)
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.err)
	}
	creates := 0
	for _, c := range r.calls {
		if !strings.HasPrefix(c, "is instance-create ") && !strings.HasPrefix(c, "is image-create ") {
			continue
		}
		creates++
		if !strings.Contains(c, "--resource-group-name vsphere-2-vpc-rg") {
			t.Errorf("a create call has no resource group: %s", c)
		}
		if f := strings.Fields(c); !strings.HasPrefix(f[2], "v2v-t4-") {
			t.Errorf("a create call is not named with the prefix: %s", c)
		}
	}
	if creates != 2 {
		t.Errorf("%d create calls, want 2 (the build VSI and the image)", creates)
	}
	vsi := r.calls[r.index("is instance-create ")]
	for _, want := range []string{"v2v-t4-worker-build v2v-vpc eu-de-3 bx2-2x8 build-subnet", "--keys v2v-key", "\"capacity\":30", "project:vsphere-2-vpc",
		"--image ibm-ubuntu-24-04-3-minimal-amd64-2 "} {
		if !strings.Contains(vsi, want) {
			t.Errorf("the build VSI call lacks %q: %s", want, vsi)
		}
	}
	if img := r.calls[r.index("is image-create ")]; !strings.HasPrefix(img, "is image-create v2v-t4-worker-image --source-volume vol-1") {
		t.Errorf("the image call is wrong: %s", img)
	}
	tagged := map[string]bool{}
	for _, c := range r.calls {
		if strings.HasPrefix(c, "resource tag-attach ") {
			if !strings.Contains(c, "--tag-names project:vsphere-2-vpc") {
				t.Errorf("a tag call carries the wrong tag: %s", c)
			}
			tagged[strings.Fields(c)[len(strings.Fields(c))-1]] = true
		}
	}
	if !tagged["crn:vsi-1"] || !tagged["crn:img-1"] {
		t.Errorf("the VSI and the image are not both tagged: %v", tagged)
	}
	if !strings.Contains(r.out, "V2V_WORKER_IMAGE=v2v-t4-worker-image") {
		t.Errorf("the image name for V2V_WORKER_IMAGE is not printed: %s", r.out)
	}
	if got := mustRead(t, filepath.Join(r.dir, "target-region")); got != "eu-de\n" {
		t.Errorf("ibmcloud target -r got %q, want eu-de", got)
	}
	if got := mustRead(t, filepath.Join(r.dir, "target-group")); got != "vsphere-2-vpc-rg\n" {
		t.Errorf("ibmcloud target -g got %q", got)
	}
}

func TestBuildScriptRendersTheDownloadAddress(t *testing.T) {
	// The script removes its rendered file at exit, so the fake keeps a copy when the VSI is created.
	r := runBuild(t, nil, "--virtio-win-url", "https://mirror.example/a&b/virtio-win.iso")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.err)
	}
	ud := mustRead(t, filepath.Join(r.dir, "user-data.yaml"))
	if !strings.Contains(ud, "curl -fsSL --retry 5 -o /usr/share/virtio-win/virtio-win.iso 'https://mirror.example/a&b/virtio-win.iso'") || strings.Contains(ud, "${virtio_win_url}") {
		t.Errorf("the address is not rendered into the build file:\n%s", ud)
	}
	d := runBuild(t, nil)
	if !strings.Contains(mustRead(t, filepath.Join(d.dir, "user-data.yaml")), "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso") {
		t.Error("the default address is not used")
	}
}

func TestBuildScriptRendersTheCryptsetupAddress(t *testing.T) {
	r := runBuild(t, nil, "--cryptsetup-url", "https://mirror.example/c&d/cryptsetup-2.8.9.tar.xz")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.err)
	}
	ud := mustRead(t, filepath.Join(r.dir, "user-data.yaml"))
	if !strings.Contains(ud, "-o /root/cryptsetup-build/cryptsetup.tar.xz 'https://mirror.example/c&d/cryptsetup-2.8.9.tar.xz'") || strings.Contains(ud, "${cryptsetup_url}") {
		t.Errorf("the address is not rendered into the build file:\n%s", ud)
	}
	d := runBuild(t, nil)
	if !strings.Contains(mustRead(t, filepath.Join(d.dir, "user-data.yaml")), "'https://cdn.kernel.org/pub/linux/utils/cryptsetup/v2.8/cryptsetup-2.8.9.tar.xz'") {
		t.Error("the default address is not used")
	}
}

func TestBuildScriptDeletesBuildVSIOnlyAfterImageAvailable(t *testing.T) {
	r := runBuild(t, []string{"FAKE_IMAGE_STATUSES=pending,pending,available"})
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.err)
	}
	del, avail, pending := r.index("is instance-delete"), r.lastIndex("served image available"), r.index("served image pending")
	if del < 0 || avail < 0 || pending < 0 {
		t.Fatalf("calls: %v", r.calls)
	}
	if !(pending < avail && avail < del) {
		t.Errorf("the VSI was deleted at call %d; the image became available at %d (calls %v)", del, avail, r.calls)
	}
	if r.lastIndex("is instance-delete") != del || !strings.Contains(r.calls[del], "vsi-1") {
		t.Errorf("expected one delete of vsi-1: %v", r.calls)
	}
}

func TestBuildScriptKeepsVSIWhenImageFails(t *testing.T) {
	r := runBuild(t, []string{"FAKE_IMAGE_STATUSES=pending,failed"})
	if r.code == 0 || r.index("is instance-delete") >= 0 {
		t.Errorf("exit %d, delete at %d; a failed image must keep the build VSI", r.code, r.index("is instance-delete"))
	}
	if !strings.Contains(r.err, "v2v-t4-worker-build") {
		t.Errorf("the VSI is not named: %s", r.err)
	}
}

func TestBuildScriptRefusesExistingImage(t *testing.T) {
	r := runBuild(t, []string{"FAKE_EXISTING_IMAGE=v2v-t4-worker-image"})
	if r.code != 1 {
		t.Fatalf("exit %d, want 1", r.code)
	}
	if !strings.Contains(r.err, "v2v-t4-worker-image already exists") {
		t.Errorf("the refusal does not name the image: %s", r.err)
	}
	if r.index("is instance-create") >= 0 {
		t.Error("a VSI was created")
	}
}

func TestBuildScriptTimeoutLeavesVSIAndNamesIt(t *testing.T) {
	r := runBuild(t, []string{"FAKE_VSI_STATUSES=running"}, "--timeout-minutes", "1")
	if r.code != 1 {
		t.Fatalf("exit %d, want 1", r.code)
	}
	if !strings.Contains(r.err, "v2v-t4-worker-build") {
		t.Errorf("the timeout does not name the VSI: %s", r.err)
	}
	if r.index("is instance-delete") >= 0 || r.index("is image-create") >= 0 {
		t.Errorf("after a timeout the script must leave the VSI and make no image: %v", r.calls)
	}
}

func TestBuildScriptUsesItsOwnCLIHomeAndNeverPrintsTheKey(t *testing.T) {
	r := runBuild(t, nil)
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.err)
	}
	operator := filepath.Join(r.dir, "operator-home")
	if got := mustRead(t, filepath.Join(operator, ".bluemix", "config.json")); got != "operator target" {
		t.Errorf("the operator's CLI config changed: %q", got)
	}
	homes := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(mustRead(t, filepath.Join(r.dir, "env"))), "\n") {
		h := strings.Fields(l)[0]
		homes[h] = true
		if h == "home="+operator || h == "home=" {
			t.Errorf("a call ran in the operator's CLI home: %s", l)
		}
	}
	if len(homes) != 1 {
		t.Errorf("calls used more than one CLI home: %v", homes)
	}
	for h := range homes {
		if _, err := os.Stat(strings.TrimPrefix(h, "home=")); err == nil {
			t.Error("the private CLI home was not removed")
		}
	}
	login, set, check := r.index("login "), r.index("target -r eu-de -g vsphere-2-vpc-rg"), r.index("target --output json")
	if login < 0 || !(login < set && set < check && check < r.index("is images")) {
		t.Errorf("the script did not log in, then target the region and group, then check: %v", r.calls)
	}
	all := strings.Join(r.calls, "\n") + r.out + r.err
	if strings.Contains(all, "test-key-value") {
		t.Error("the API key appears in a call or in the output")
	}
}

func TestBuildScriptNeedsAnAPIKey(t *testing.T) {
	r := runBuild(t, []string{"IBMCLOUD_API_KEY=", "IC_API_KEY="})
	if r.code != 2 && r.code != 1 || r.index("is instance-create") >= 0 {
		t.Errorf("exit %d, calls %v", r.code, r.calls)
	}
}

func TestBuildScriptRefusesWhenTargetIsAnotherRegion(t *testing.T) {
	r := runBuild(t, []string{"FAKE_TARGET_REGION=us-south"})
	if r.code != 1 {
		t.Fatalf("exit %d, want 1", r.code)
	}
	if !strings.Contains(r.err, "us-south") || !strings.Contains(r.err, "eu-de") {
		t.Errorf("the refusal does not name both regions: %s", r.err)
	}
	if r.index("is instance-create") >= 0 || r.index("is images") >= 0 {
		t.Errorf("a call that makes or reads resources ran: %v", r.calls)
	}
}

func TestBuildScriptRetriesImageCreateWhileVolumeBusy(t *testing.T) {
	r := runBuild(t, []string{"FAKE_IMAGE_CREATE_ATTEMPTS=busy,busy,ok"})
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.err)
	}
	n := 0
	for _, c := range r.calls {
		if strings.HasPrefix(c, "is image-create ") {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d image-create calls, want 3", n)
	}
	r = runBuild(t, []string{"FAKE_IMAGE_CREATE_ATTEMPTS=busy"})
	if r.code != 1 || r.index("is instance-delete") >= 0 || !strings.Contains(r.err, "v2v-t4-worker-build") {
		t.Errorf("a volume that stays busy must keep and name the VSI: exit %d, %s", r.code, r.err)
	}
}

func TestBuildScriptRefusesSubnetInAnotherZone(t *testing.T) {
	r := runBuild(t, nil, "--zone", "eu-de-1")
	if r.code != 1 || r.index("is instance-create") >= 0 {
		t.Errorf("exit %d, calls %v", r.code, r.calls)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
