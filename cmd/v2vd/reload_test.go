package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

const londonOnly = "sources:\n  - {name: london-vc, kind: vcenter, url: 'https://vc-london.example/sdk', thumbprint: AB}\n"

// reloadRig is a v2vd's reload: an env file and a sources file on disk, the environment v2vd started with (the env file
// as systemd read it at start, plus what the unit sets), the set loaded from it, and the moves' records.
type reloadRig struct {
	t       *testing.T
	dir     string
	envPath string
	srcPath string
	start   map[string]string
	held    *sources.Holder
	st      *store.FileStore
	mu      sync.Mutex
	lines   []string
	r       *reloader
}

func newReloadRig(t *testing.T, envText, srcText string) *reloadRig {
	t.Helper()
	dir := t.TempDir()
	g := &reloadRig{t: t, dir: dir, envPath: filepath.Join(dir, "v2vd.env"), srcPath: filepath.Join(dir, "v2vd-sources.yaml"), st: store.NewFileStore(dir)}
	g.writeSources(srcText)
	g.writeEnv(envText)
	parsed, err := sources.ParseEnvFile([]byte(g.envText(envText)))
	if err != nil {
		t.Fatal(err)
	}
	g.start = map[string]string{"V2V_DATA_DIR": "/var/lib/v2vd", sources.EnvFileVar: g.envPath}
	for k, v := range parsed {
		g.start[k] = v
	}
	set, err := sources.Load(env(g.start), os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	g.held = sources.NewHolder(set)
	g.r = newReloader(g.held, env(g.start), os.ReadFile, g.st.ListRecords, g.log)
	return g
}

// envText puts the sources file's path into the env file, as install.sh and Terraform do.
func (g *reloadRig) envText(text string) string {
	return text + "V2V_SOURCES_FILE=" + g.srcPath + "\n"
}

func (g *reloadRig) writeEnv(text string) {
	g.t.Helper()
	if err := os.WriteFile(g.envPath, []byte(g.envText(text)), 0o640); err != nil {
		g.t.Fatal(err)
	}
}

func (g *reloadRig) writeSources(text string) {
	g.t.Helper()
	if err := os.WriteFile(g.srcPath, []byte(text), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *reloadRig) log(line string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lines = append(g.lines, line)
}

func (g *reloadRig) logText() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Join(g.lines, "\n")
}

func (g *reloadRig) running(id, source string) {
	g.t.Helper()
	p := plan.Plan{Version: 1, Mode: plan.ModeCold, VM: plan.Source{VCenter: "https://vc-paris.example/sdk", MoRef: "vm-1"}}
	rec := store.Record{ID: id, Plan: p, Outcome: store.Outcome{Status: store.StatusRunning},
		Source: &store.SourceRef{Name: source, Kind: "vcenter", Address: sources.NormalizeAddress("https://vc-paris.example/sdk")}}
	if err := g.st.SaveRecord(rec); err != nil {
		g.t.Fatal(err)
	}
}

func (g *reloadRig) end(id string) {
	g.t.Helper()
	rec, err := g.st.LoadRecord(id)
	if err != nil {
		g.t.Fatal(err)
	}
	rec.Outcome.Status = store.StatusSucceeded
	if err := g.st.SaveRecord(rec); err != nil {
		g.t.Fatal(err)
	}
}

const legacyEnvText = "IC_API_KEY=key\nGOVC_URL=vc.example\nGOVC_USERNAME=admin\nGOVC_PASSWORD=\"pw-start-do-not-print\"\nGOVC_THUMBPRINT=AA:BB\nV2V_ACCESS_GROUP_ID=ag\nV2V_SRC_LONDON_VC_USERNAME=lon\nV2V_SRC_LONDON_VC_PASSWORD=\"pw-london-do-not-print\"\n"

func TestAReloadAddsASourceAndItIsUsableAtOnce(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	g.writeSources(londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n")
	g.writeEnv(legacyEnvText + "V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=\"pw-paris-do-not-print\"\n")
	g.r.reload()
	set := g.held.Current()
	src, err := set.Resolve(sources.VCenter, "paris-vc", "")
	if err != nil || src.State != sources.Active {
		t.Fatalf("%+v %v\n%s", src, err, g.logText())
	}
	if set.Env("paris-vc", env(g.start))("GOVC_PASSWORD") != "pw-paris-do-not-print" {
		t.Fatal("the added source has no login")
	}
	text := g.logText()
	if !strings.Contains(text, "sources reloaded: added paris-vc; changed none; removed none") || strings.Contains(text, "do-not-print") {
		t.Fatalf("%s", text)
	}
}

func TestAReloadWithAFaultKeepsTheOldSetAndListsEveryFault(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	before := g.held.Current()
	g.writeSources(londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk'}\n")
	g.r.reload()
	if g.held.Current() != before {
		t.Fatal("a reload with a fault changed the set in force")
	}
	text := g.logText()
	if strings.Count(text, "sources-reload-refused") != 1 || !strings.Contains(text, "paris-vc") || !strings.Contains(text, "thumbprint") ||
		!strings.Contains(text, sources.LoginVar("paris-vc", sources.PasswordPart)) || strings.Contains(text, "do-not-print") {
		t.Fatalf("%s", text)
	}
	g.writeSources(londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n")
	g.writeEnv(legacyEnvText + "V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=p\n")
	g.r.reload()
	if _, ok := g.held.Current().Get("paris-vc"); !ok {
		t.Fatal("the next good reload did not apply")
	}
}

func TestAReloadOfAnEnvFileThatCannotBeReadOrParsedIsRefused(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	before := g.held.Current()
	if err := os.WriteFile(g.envPath, []byte("GOVC_PASSWORD=\"secret-not-closed\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	g.r.reload()
	if err := os.Remove(g.envPath); err != nil {
		t.Fatal(err)
	}
	g.r.reload()
	text := g.logText()
	if g.held.Current() != before || strings.Count(text, "sources-reload-refused") != 2 || !strings.Contains(text, "line 1") ||
		!strings.Contains(text, g.envPath) || strings.Contains(text, "secret-not-closed") {
		t.Fatalf("%s", text)
	}
}

func TestAReloadNamesASettingThatNeedsARestartAndAppliesTheSources(t *testing.T) {
	g := newReloadRig(t, legacyEnvText+"V2V_MAX_MOVES=10\n", londonOnly)
	g.writeEnv(legacyEnvText + "V2V_MAX_MOVES=12\nV2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=p\n")
	g.writeSources(londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n")
	g.r.reload()
	text := g.logText()
	if !strings.Contains(text, "V2V_MAX_MOVES changed") || strings.Contains(text, "=12") || strings.Contains(text, " 12") {
		t.Fatalf("%s", text)
	}
	if strings.Contains(text, "V2V_DATA_DIR") {
		t.Fatalf("a setting the unit gives, not the env file, is not a change: %s", text)
	}
	if _, ok := g.held.Current().Get("paris-vc"); !ok {
		t.Fatal("the sources were not applied")
	}
}

func TestAReloadAppliesAChangedLegacyLoginToNewWorkOnly(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	pinned := g.held.Current()
	g.writeEnv(strings.Replace(legacyEnvText, "pw-start-do-not-print", "pw-new-do-not-print", 1))
	g.r.reload()
	if v := g.held.Current().Env("vcenter", env(g.start))("GOVC_PASSWORD"); v != "pw-new-do-not-print" {
		t.Fatalf("new work: %q", v)
	}
	if v := pinned.Env("vcenter", env(g.start))("GOVC_PASSWORD"); v != "pw-start-do-not-print" {
		t.Fatalf("a running move's own set: %q", v)
	}
	if !strings.Contains(g.logText(), "changed vcenter") {
		t.Fatal(g.logText())
	}
}

func TestAReloadThatChangesAnAddressRefusesTheOldMovesOfThatSource(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	g.writeSources("sources:\n  - {name: london-vc, kind: vcenter, url: 'https://vc-london-2.example/sdk', thumbprint: AB}\n")
	g.r.reload()
	_, err := g.held.Current().ResolveRecord("london-vc", sources.VCenter, "https://vc-london.example/sdk")
	if err == nil || !strings.Contains(err.Error(), "vc-london-2.example") {
		t.Fatalf("%v", err)
	}
}

func TestAReloadKeepsARemovedSourceWithRunningMovesUntilItsLastMoveEnds(t *testing.T) {
	two := londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n"
	g := newReloadRig(t, legacyEnvText+"V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=p\n", two)
	g.running("m1", "paris-vc")
	g.writeSources(londonOnly)
	g.r.reload()
	src, ok := g.held.Current().Get("paris-vc")
	if !ok || src.State != sources.Removing {
		t.Fatalf("%+v %v", src, ok)
	}
	if _, err := g.held.Current().ResolveRecord("paris-vc", sources.VCenter, "https://vc-paris.example/sdk"); err != nil {
		t.Fatalf("the running move's cancel and tidy: %v", err)
	}
	text := g.logText()
	if !strings.Contains(text, "removed paris-vc") || !strings.Contains(text, "source paris-vc is removed from the sources but moves are running on it") {
		t.Fatal(text)
	}
	g.r.sweep()
	if _, ok := g.held.Current().Get("paris-vc"); !ok {
		t.Fatal("swept while its move runs")
	}
	g.end("m1")
	g.r.sweep()
	if _, ok := g.held.Current().Get("paris-vc"); ok {
		t.Fatal("kept after its last move ended")
	}
	if !strings.Contains(g.logText(), "source paris-vc, which was being removed, has no running move left and is gone") {
		t.Fatal(g.logText())
	}
}

func TestAReloadRemovesASourceWithNoRunningMoveAtOnce(t *testing.T) {
	two := londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n"
	g := newReloadRig(t, legacyEnvText+"V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=p\n", two)
	g.running("m1", "london-vc")
	g.writeSources(londonOnly)
	g.r.reload()
	if _, ok := g.held.Current().Get("paris-vc"); ok {
		t.Fatal("a removed source with no running move stayed")
	}
}

// v2vd reloads on SIGHUP in the same process: it keeps serving, with the same process id, and the new set is in force.
func TestSighupReloadsTheSourcesWithoutStoppingV2vd(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	r := newRig(t, 0)
	set := g.held.Current()
	r.cfg.Sources = set
	r.deps.CheckVCenter = func(context.Context, string) error { return nil }
	r.deps.Moves.Sources = g.held
	r.deps.Moves.Getenv = env(g.start)
	r.deps.Hangup = hup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := r.start(ctx)
	addr := r.addr(t, out)
	pid := os.Getpid()
	g.writeSources(londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n")
	g.writeEnv(legacyEnvText + "V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=p\n")
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := g.held.Current().Get("paris-vc"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SIGHUP did not reload the sources")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if code, err := health(addr); err != nil || code != 200 || os.Getpid() != pid {
		t.Fatalf("v2vd stopped serving: %d %v", code, err)
	}
	cancel()
	within(t, out, 5*time.Second)
}

func TestAReloadKeepsHidingALoginItReplaced(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	g.writeEnv(strings.Replace(legacyEnvText, "pw-start-do-not-print", "pw-new-do-not-print", 1))
	g.r.reload()
	secrets := strings.Join(g.held.Current().Secrets(), " ")
	if !strings.Contains(secrets, "pw-start-do-not-print") || !strings.Contains(secrets, "pw-new-do-not-print") {
		t.Fatal("a running move's login is no longer hidden")
	}
}

func TestAReloadWithANonHTTPSURLIsRefusedWhole(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	before := g.held.Current()
	g.writeSources(londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'http://secret-host.example/sdk', thumbprint: CD}\n")
	g.writeEnv(legacyEnvText + "V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=p\n")
	g.r.reload()
	text := g.logText()
	if g.held.Current() != before || strings.Count(text, "sources-reload-refused") != 1 || !strings.Contains(text, "paris-vc") ||
		!strings.Contains(text, "url") || strings.Contains(text, "secret-host") {
		t.Fatal(text)
	}
}

// v2vd runs as the v2vd user and cannot write the env file, which root owns. When a source leaves the set in force, it
// names the login lines that are now stale and the command that removes them, and never a value.
func TestASourceThatLeavesTheSetInForceNamesItsStaleLogin(t *testing.T) {
	two := londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n"
	g := newReloadRig(t, legacyEnvText+"V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=\"pw-paris-do-not-print\"\n", two)
	g.running("m1", "paris-vc")
	g.writeSources(londonOnly)
	g.r.reload()
	if strings.Contains(g.logText(), "has left the sources") {
		t.Fatal("a login was called stale while a move still runs on its source:\n" + g.logText())
	}
	g.end("m1")
	g.r.sweep()
	text := g.logText()
	if strings.Count(text, "has left the sources") != 1 || !strings.Contains(text, "V2V_SRC_PARIS_VC_*") ||
		!strings.Contains(text, "v2v-set-credentials forget paris-vc") || strings.Contains(text, "do-not-print") {
		t.Fatal(text)
	}
}

func TestAReloadThatRemovesASourceWithNoMoveNamesItsStaleLogin(t *testing.T) {
	two := londonOnly + "  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}\n"
	g := newReloadRig(t, legacyEnvText+"V2V_SRC_PARIS_VC_USERNAME=par\nV2V_SRC_PARIS_VC_PASSWORD=p\n", two)
	g.writeSources(londonOnly)
	g.r.reload()
	text := g.logText()
	if strings.Count(text, "has left the sources") != 1 || !strings.Contains(text, "forget paris-vc") {
		t.Fatal(text)
	}
}

// A legacy source keeps its own variables, which no sources file removes, so none is called stale.
func TestARemovedLegacySourceIsNotCalledStale(t *testing.T) {
	g := newReloadRig(t, legacyEnvText, londonOnly)
	g.writeEnv(strings.Replace(legacyEnvText, "GOVC_URL=vc.example\n", "", 1))
	g.r.reload()
	if strings.Contains(g.logText(), "has left the sources") {
		t.Fatal(g.logText())
	}
}
