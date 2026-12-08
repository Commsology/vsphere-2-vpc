package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

func sourcesFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "v2vd-sources.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// addLogins gives each named file source its login, so a test of something else loads.
func addLogins(e map[string]string, names ...string) {
	for _, n := range names {
		for _, part := range []string{sources.UsernamePart, sources.PasswordPart} {
			e[sources.LoginVar(n, part)] = "login-of-" + n
		}
	}
}

const twoMoreVCenters = `sources:
  - {name: london-vc, kind: vcenter, url: 'https://vc-london.example/sdk', thumbprint: AB}
  - {name: paris-vc, kind: vcenter, url: 'https://vc-paris.example/sdk', thumbprint: CD}
`

func TestConfigReadsTheSourcesFileBesideTheLegacyVariables(t *testing.T) {
	e := fullEnv()
	e["V2V_SOURCES_FILE"] = sourcesFile(t, twoMoreVCenters)
	addLogins(e, "london-vc", "paris-vc")
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if c.Sources == nil || len(c.Sources.All()) != 3 || len(c.Sources.OfKind(sources.VCenter)) != 3 {
		t.Fatalf("%+v", c.Sources)
	}
	if c.VCenterURL != "vc.example" {
		t.Fatalf("the legacy vCenter stays the default and the address the settings show: %q", c.VCenterURL)
	}
}

func TestConfigListsTheSourcesFileFaultsWithEveryOtherFault(t *testing.T) {
	e := fullEnv()
	delete(e, "IC_API_KEY")
	e["V2V_SOURCES_FILE"] = sourcesFile(t, "sources:\n  - {name: lon, kind: vcenter, url: 'https://vc.example'}\n")
	_, err := loadConfig(env(e))
	if err == nil || !strings.Contains(err.Error(), "IC_API_KEY") || !strings.Contains(err.Error(), "lon has no thumbprint") || strings.Contains(err.Error(), "pw") {
		t.Fatalf("%v", err)
	}
	e = fullEnv()
	e["V2V_SOURCES_FILE"] = filepath.Join(t.TempDir(), "missing.yaml")
	if _, err := loadConfig(env(e)); help.CodeOf(err) != "sources-file-unreadable" {
		t.Fatalf("%v", err)
	}
}

func TestConfigStartsWithOnlyASourcesFile(t *testing.T) {
	e := without(fullEnv(), govcNames...)
	e["V2V_SOURCES_FILE"] = sourcesFile(t, "sources:\n  - {name: a-vbr, kind: vbr, url: 'https://vbr-a.example:9419'}\n  - {name: b-vbr, kind: vbr, url: 'https://vbr-b.example:9419'}\n")
	addLogins(e, "a-vbr", "b-vbr")
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if !c.VBRSet || c.VBRURL != "" || c.VCenterURL != "" {
		t.Fatalf("two VBR sources and no default: set, with no one address to show: %+v", c)
	}
}

func setOf(t *testing.T, e map[string]string) *sources.Set {
	t.Helper()
	s, err := sources.Load(env(e), os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// checkVCenterAtStart checks every vCenter source in parallel; it stops v2vd only when every source fails.
func TestEveryVCenterSourceIsCheckedAtStartAndOneFailureIsAWarning(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	e := fullEnv()
	e["V2V_SOURCES_FILE"] = sourcesFile(t, twoMoreVCenters)
	addLogins(e, "london-vc", "paris-vc")
	cfg := config{Sources: setOf(t, e)}
	var mu sync.Mutex
	var checked []string
	var started sync.WaitGroup
	started.Add(3)
	d := serveDeps{CheckVCenter: func(_ context.Context, u string) error {
		mu.Lock()
		checked = append(checked, u)
		mu.Unlock()
		started.Done()
		started.Wait() // every check must have started, so they run in parallel
		if strings.Contains(u, "paris") {
			return help.Errorf("vcenter-unreachable", "vc-paris.example:443", "i/o timeout")
		}
		return nil
	}}
	done := make(chan error, 1)
	go func() { done <- checkVCenterAtStart(context.Background(), cfg, d) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the checks did not run in parallel")
	}
	if len(checked) != 3 {
		t.Fatalf("%v", checked)
	}
	if strings.Count(buf.String(), "warning:") != 1 || !strings.Contains(buf.String(), "paris-vc") || !strings.Contains(buf.String(), "vcenter-unreachable") {
		t.Fatalf("want one warning naming paris-vc: %q", buf.String())
	}
}

func TestStartStopsWhenEveryVCenterSourceFailsAndThereIsNoOtherSource(t *testing.T) {
	e := fullEnv()
	e["V2V_SOURCES_FILE"] = sourcesFile(t, twoMoreVCenters)
	addLogins(e, "london-vc", "paris-vc")
	cfg := config{Sources: setOf(t, e)}
	d := serveDeps{CheckVCenter: func(_ context.Context, u string) error {
		return help.Errorf("vcenter-unreachable", normalizeForTest(u), "i/o timeout")
	}}
	err := checkVCenterAtStart(context.Background(), cfg, d)
	if err == nil || !strings.Contains(err.Error(), "london-vc") || !strings.Contains(err.Error(), "paris-vc") || !strings.Contains(err.Error(), "vc.example") {
		t.Fatalf("%v", err)
	}
	// one vCenter only: today's error, unchanged
	cfg = config{Sources: setOf(t, fullEnv())}
	want := help.Errorf("vcenter-name-unresolvable", "vc.example", "no such host")
	d.CheckVCenter = func(context.Context, string) error { return want }
	if err := checkVCenterAtStart(context.Background(), cfg, d); err != want {
		t.Fatalf("%v", err)
	}
}

// Two VBR sources with no default still mean Veeam moves work, so a failing vCenter does not stop v2vd.
func TestStartGoesOnWhenTheVCenterFailsAndNamedVBRSourcesExist(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	e := fullEnv()
	e["V2V_SOURCES_FILE"] = sourcesFile(t, "sources:\n  - {name: a-vbr, kind: vbr, url: 'https://vbr-a.example:9419'}\n  - {name: b-vbr, kind: vbr, url: 'https://vbr-b.example:9419'}\n")
	addLogins(e, "a-vbr", "b-vbr")
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	d := serveDeps{CheckVCenter: func(context.Context, string) error {
		return help.Errorf("vcenter-unreachable", "vc.example:443", "i/o timeout")
	}}
	if err := checkVCenterAtStart(context.Background(), c, d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "vcenter-unreachable") {
		t.Fatalf("%q", buf.String())
	}
}

func normalizeForTest(u string) string { return sources.NormalizeAddress(u) }

// The start log lists every source with its kind, host and certificate rule, and every warning; never a login.
func TestServeLogsTheSourcesAndTheirWarningsAndServesThem(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	e := fullEnv()
	e["V2V_SOURCES_FILE"] = sourcesFile(t, twoMoreVCenters+"  - {name: lab-vbr, kind: vbr, url: 'https://vbr.example:9419', insecureTls: true}\n"+
		"  - {name: lab-b, kind: vcenter, url: 'https://VC.example/sdk', thumbprint: AA}\n")
	addLogins(e, "london-vc", "paris-vc", "lab-vbr", "lab-b")
	e["V2V_SRC_LAB_VBR_PASSWORD"] = "lab-vbr-pw-do-not-print"
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, 0)
	r.cfg.Sources = c.Sources
	r.deps.CheckVCenter = func(context.Context, string) error { return nil }
	r.deps.CheckSource = func(_ context.Context, s sources.Source) error {
		if s.Name == "paris-vc" {
			return errors.New("paris does not answer")
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := r.start(ctx)
	addr := r.addr(t, out)
	cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	req, _ := http.NewRequest("GET", "https://"+addr+"/api/v1/sources", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Name      string `json:"name"`
		Reachable *bool  `json:"reachable"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	cancel()
	within(t, out, 5*time.Second)
	if resp.StatusCode != 200 || len(list) != 5 {
		t.Fatalf("%d %+v", resp.StatusCode, list)
	}
	for _, s := range list {
		if s.Reachable == nil || *s.Reachable == (s.Name == "paris-vc") {
			t.Errorf("%s reachable %v", s.Name, s.Reachable)
		}
	}
	logText := buf.String()
	for _, want := range []string{"source vcenter: vcenter, vc.example, certificate pinned", "source london-vc: vcenter, vc-london.example, certificate pinned",
		"source lab-vbr: vbr, vbr.example:9419, certificate not checked", "warning: source lab-vbr does not check its certificate",
		"warning: sources vcenter, lab-b have one address"} {
		if !strings.Contains(logText, want) {
			t.Errorf("the log lacks %q:\n%s", want, logText)
		}
	}
	if strings.Contains(logText, "do-not-print") {
		t.Fatal("the log shows a login")
	}
}

// The sources list's check looks up a source's host and connects to its port; a vCenter is checked as at start.
func TestCheckSourceLooksUpAndConnectsWithNoLogin(t *testing.T) {
	var dialled []string
	lookup := func(_ context.Context, h string) ([]string, error) {
		if h == "dead.example" {
			return nil, errors.New("no such host")
		}
		return []string{"10.0.0.1"}, nil
	}
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		dialled = append(dialled, addr)
		if strings.HasPrefix(addr, "down.example") {
			return nil, errors.New("i/o timeout")
		}
		c, _ := net.Pipe()
		return c, nil
	}
	for _, c := range []struct {
		src  sources.Source
		code string
	}{
		{sources.Source{Name: "a", Kind: sources.VBR, Address: "https://vbr.example:9419"}, ""},
		{sources.Source{Name: "b", Kind: sources.OCPV, Address: "https://api.example"}, ""},
		{sources.Source{Name: "c", Kind: sources.HyperV, Address: "https://dead.example:5986"}, "source-name-unresolvable"},
		{sources.Source{Name: "d", Kind: sources.VBR, Address: "https://down.example:9419"}, "source-connect-failed"},
		{sources.Source{Name: "e", Kind: sources.VCenter, URL: "https://admin:pw-do-not-print@down.example/sdk", Address: "https://down.example"}, "vcenter-unreachable"},
	} {
		err := checkSource(context.Background(), c.src, lookup, dial)
		if help.CodeOf(err) != c.code || (err != nil && strings.Contains(err.Error(), "pw-do-not-print")) {
			t.Errorf("%s: %v", c.src.Name, err)
		}
	}
	if strings.Join(dialled, ",") != "vbr.example:9419,api.example:443,down.example:9419,down.example:443" {
		t.Fatalf("%v", dialled)
	}
}

// A login written into a vCenter's address never reaches the start check, its error or the log.
func TestTheStartCheckNeverSeesALoginInTheAddress(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	e := vbrEnv(fullEnv())
	e["GOVC_URL"] = "https://admin:s3cret-pw@vc.example/sdk"
	cfg := config{Sources: setOf(t, e)}
	var seen []string
	d := serveDeps{CheckVCenter: func(_ context.Context, u string) error {
		seen = append(seen, u)
		return help.Errorf("vcenter-unreachable", u, "i/o timeout")
	}}
	err := checkVCenterAtStart(context.Background(), cfg, d)
	if err != nil || len(seen) != 1 || strings.Contains(seen[0], "s3cret-pw") || strings.Contains(buf.String(), "s3cret-pw") || !strings.Contains(buf.String(), "vc.example") {
		t.Fatalf("err %v seen %q log %q", err, seen, buf.String())
	}
	var dialled []string
	_ = checkSource(context.Background(), sources.Source{Name: "vcenter", Kind: sources.VCenter, URL: e["GOVC_URL"], Address: "https://vc.example"},
		func(_ context.Context, h string) ([]string, error) {
			dialled = append(dialled, h)
			return []string{"10.0.0.1"}, nil
		},
		func(_ context.Context, _, addr string) (net.Conn, error) {
			dialled = append(dialled, addr)
			return nil, errors.New("down")
		})
	if strings.Contains(strings.Join(dialled, ","), "s3cret-pw") {
		t.Fatalf("%v", dialled)
	}
}

// v2vd puts the sources it loaded into the holder its engines' secret filters read (the one DefaultDeps makes), so a
// named source's login is hidden in every move's logs, and the API reads the same holder.
func TestServePutsTheSourcesIntoTheHolderTheEnginesFiltersRead(t *testing.T) {
	e := fullEnv()
	e["V2V_SOURCES_FILE"] = sourcesFile(t, twoMoreVCenters)
	addLogins(e, "london-vc", "paris-vc")
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, 0)
	r.cfg.Sources = c.Sources
	r.deps.CheckVCenter = func(context.Context, string) error { return nil }
	held := sources.NewHolder(nil)
	r.deps.Moves.Sources = held
	ctx, cancel := context.WithCancel(context.Background())
	out := r.start(ctx)
	r.addr(t, out)
	got := held.Current()
	cancel()
	within(t, out, 5*time.Second)
	if got != c.Sources {
		t.Fatal("the engines' holder does not hold the sources v2vd loaded")
	}
}
