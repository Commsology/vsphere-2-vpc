package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

const parisURL = "https://vc-paris.example.com/sdk"

// withParisDown makes paris-vc, hv-a and ocp-b fail the reachability check and refuse every connection, and records each
// source a connection was opened to. Every other source answers.
func (e *env) withParisDown(t *testing.T) *[]string {
	t.Helper()
	e.withSeveralSources(t)
	down := map[string]bool{"paris-vc": true, "hv-a": true, "ocp-b": true}
	var opened []string
	check := func(_ context.Context, s sources.Source) error {
		if down[s.Name] {
			return errors.New("this server cannot connect to " + s.Host())
		}
		return nil
	}
	m := &e.deps.Moves
	m.Reach = check
	refused := errors.New("dial tcp 10.0.0.9:443: connect: connection refused")
	m.ListVMs = func(_ context.Context, cfg nfc.VCenterConfig, _ string) ([]vsphere.VM, error) {
		if cfg.URL == parisURL {
			return nil, refused
		}
		return nil, nil
	}
	m.NewSource = func(_ context.Context, cfg nfc.VCenterConfig) (moves.VMSource, error) {
		opened = append(opened, cfg.URL)
		if cfg.URL == parisURL {
			return nil, refused
		}
		return e.src, nil
	}
	m.NewHyperV = func(hyperv.Config) (moves.HyperV, error) { return nil, refused }
	m.NewOCPV = func(cfg ocpv.Config) (moves.OCPV, error) {
		if cfg.URL == "https://api.b.example:6443" {
			return nil, refused
		}
		return e.oc, nil
	}
	e.deps.SourceCheck = &sources.Checker{Check: check, Now: time.Now}
	e.h = New(e.deps)
	return &opened
}

func wantUnreachableAnswer(t *testing.T, what string, code int, body, name string) {
	t.Helper()
	if code != http.StatusBadGateway || !strings.Contains(body, `"code":"source-unreachable"`) || !strings.Contains(body, name) {
		t.Fatalf("%s: %d %s, want 502 source-unreachable naming %s", what, code, body, name)
	}
}

func TestAListingOfASourceThatDoesNotAnswerSaysSoAndNamesIt(t *testing.T) {
	e := newEnv(t, 0)
	e.withParisDown(t)
	for path, name := range map[string]string{
		"/vsphere/vms?source=paris-vc":          "paris-vc",
		"/hyperv/vms?source=hv-a":               "hv-a",
		"/ocpv/vms?namespace=apps&source=ocp-b": "ocp-b",
	} {
		rec := get(e.h, path)
		wantUnreachableAnswer(t, path, rec.Code, rec.Body.String(), name)
	}
	for _, path := range []string{"/vsphere/vms?source=london-vc", "/ocpv/vms?namespace=apps&source=ocp-a"} {
		if rec := get(e.h, path); rec.Code != http.StatusOK {
			t.Errorf("%s with another source down: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestAProposalOnASourceThatDoesNotAnswerSaysSoAndNamesIt(t *testing.T) {
	e := newEnv(t, 0)
	e.withParisDown(t)
	rec := post(e.h, "/plans", `{"vm":"app01","subnet":"sn-1","ip":"10.1.0.20","sourceName":"paris-vc"}`)
	wantUnreachableAnswer(t, "proposal", rec.Code, rec.Body.String(), "paris-vc")
	if rec := post(e.h, "/plans", proposeBody); rec.Code != http.StatusCreated {
		t.Fatalf("a London proposal with Paris down: %d %s", rec.Code, rec.Body)
	}
}

func TestABatchNamingASourceThatDoesNotAnswerIsRefusedWholeNamingEachEntry(t *testing.T) {
	e := newEnv(t, 5)
	opened := e.withParisDown(t)
	rec := post(e.h, "/batches/check", `{"vms":[`+
		`{"vm":"app01","subnet":"sn-1","ip":"10.1.0.21","name":"a1"},`+
		`{"vm":"app02","subnet":"sn-1","ip":"10.1.0.22","name":"a2","sourceName":"paris-vc"},`+
		`{"vm":"app03","subnet":"sn-1","ip":"10.1.0.23","name":"a3","sourceName":"paris-vc"}]}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{"entry 2 (app02)", "entry 3 (app03)", "paris-vc"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal does not name %q: %s", want, body)
		}
	}
	if strings.Contains(body, "entry 1 (app01)") {
		t.Errorf("the London entry was refused: %s", body)
	}
	for _, u := range *opened {
		if u == parisURL {
			t.Fatal("the batch check connected to the source that does not answer")
		}
	}
	if !strings.Contains(body, "source-unreachable") && !strings.Contains(body, "cannot be reached") {
		t.Errorf("the reason is not that the source cannot be reached: %s", body)
	}
}

func TestABatchWithoutTheSourceThatDoesNotAnswerPasses(t *testing.T) {
	e := newEnv(t, 5)
	e.withParisDown(t)
	rec := post(e.h, "/batches/check", `{"vms":[{"vm":"app01","subnet":"sn-1","ip":"10.1.0.21","name":"a1"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
