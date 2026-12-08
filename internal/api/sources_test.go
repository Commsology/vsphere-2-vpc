package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

func testSet(t *testing.T) *sources.Set {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sources.yaml")
	body := "sources:\n  - {name: paris-vc, kind: vcenter, url: 'https://VC-Paris.example/sdk', thumbprint: AA}\n" +
		"  - {name: lab-vbr, kind: vbr, url: 'https://vbr.example:9419', insecureTls: true}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	e := map[string]string{"GOVC_URL": "vc.example", "GOVC_USERNAME": "u", "GOVC_PASSWORD": secretPW, "GOVC_THUMBPRINT": "AA",
		"V2V_SOURCES_FILE": p, "V2V_SRC_LAB_VBR_PASSWORD": secretPW, "V2V_SRC_LAB_VBR_USERNAME": "svc",
		"V2V_SRC_PARIS_VC_USERNAME": "par", "V2V_SRC_PARIS_VC_PASSWORD": "paris-pw"}
	s, err := sources.Load(func(k string) string { return e[k] }, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// noLogins makes every login a test failure, so a sources list that logs in to a source fails the test.
func noLogins(t *testing.T, d moves.Deps) moves.Deps {
	d.NewSource = func(context.Context, nfc.VCenterConfig) (moves.VMSource, error) {
		t.Error("logged in to a vCenter")
		return nil, errors.New("no")
	}
	d.NewBackup = func(vbr.Config) (engine.Backup, error) { t.Error("logged in to VBR"); return nil, errors.New("no") }
	d.NewHyperV = func(hyperv.Config) (moves.HyperV, error) {
		t.Error("connected to Hyper-V")
		return nil, errors.New("no")
	}
	d.NewOCPV = func(ocpv.Config) (moves.OCPV, error) { t.Error("connected to OpenShift"); return nil, errors.New("no") }
	return d
}

func TestSourcesListsEverySourceWithItsRuleAndReachability(t *testing.T) {
	e := newEnv(t, 0)
	d := e.deps
	d.Moves = noLogins(t, d.Moves)
	d.Sources = sources.NewHolder(testSet(t))
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	d.SourceCheck = &sources.Checker{Now: func() time.Time { return now }, Check: func(_ context.Context, s sources.Source) error {
		calls.Add(1)
		if s.Name == "paris-vc" {
			return errors.New("cannot connect to vc-paris.example:443 (login https://admin:" + secretPW + "@vc-paris.example)")
		}
		return nil
	}}
	h := New(d)
	rec := get(h, "/sources")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	list := decode[[]SourceView](t, rec)
	if len(list) != 3 || list[0].Name != "vcenter" || list[1].Name != "paris-vc" || list[2].Name != "lab-vbr" {
		t.Fatalf("%+v", list)
	}
	vc, paris, vbrSrc := list[0], list[1], list[2]
	if vc.Kind != "vcenter" || vc.Address != "https://vc.example" || vc.Certificate != "pinned" || !vc.Default || vc.State != "active" ||
		vc.Reachable == nil || !*vc.Reachable || vc.CheckedAt == nil || !vc.CheckedAt.Equal(now) {
		t.Fatalf("%+v", vc)
	}
	if paris.Address != "https://vc-paris.example" || paris.Default || paris.Reachable == nil || *paris.Reachable || paris.Problem == "" {
		t.Fatalf("%+v", paris)
	}
	if vbrSrc.Certificate != "not checked" || !vbrSrc.Default {
		t.Fatalf("%+v", vbrSrc)
	}
	if strings.Contains(rec.Body.String(), secretPW) || strings.Contains(rec.Body.String(), "p@ss") {
		t.Fatalf("the answer shows a login: %s", rec.Body)
	}
	get(h, "/sources")
	if calls.Load() != 3 {
		t.Fatalf("a second call within 30 seconds checked again: %d", calls.Load())
	}
}

func TestSourcesWithNoSetIsAnEmptyListAndWithNoCheckerHasNoReachability(t *testing.T) {
	e := newEnv(t, 0)
	rec := get(e.h, "/sources")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	d := e.deps
	d.Sources = sources.NewHolder(testSet(t))
	rec = get(New(d), "/sources")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "reachable") || strings.Contains(rec.Body.String(), "checkedAt") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
