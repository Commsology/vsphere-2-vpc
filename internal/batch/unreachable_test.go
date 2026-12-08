package batch

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

const londonAndParis = `sources:
  - name: london-vc
    kind: vcenter
    url: https://vc-london.example.com/sdk
    thumbprint: AB:CD
    default: true
  - name: paris-vc
    kind: vcenter
    url: https://vc-paris.example.com/sdk
    thumbprint: "12:34"
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
    insecureTls: true
`

func londonAndParisSet(t *testing.T) *sources.Set {
	t.Helper()
	e := map[string]string{sources.FileVar: "/etc/v2vd-sources.yaml"}
	for _, n := range []string{"london-vc", "paris-vc", "hv-a"} {
		e[sources.LoginVar(n, sources.UsernamePart)] = "u"
		e[sources.LoginVar(n, sources.PasswordPart)] = "p"
	}
	set, err := sources.Load(func(k string) string { return e[k] }, func(string) ([]byte, error) { return []byte(londonAndParis), nil })
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestAnEntryWhoseSourceDoesNotAnswerIsRefusedBeforeItIsChecked(t *testing.T) {
	// The checker runs its checks in parallel, so the list is guarded.
	var mu sync.Mutex
	var checked []string
	reach := &sources.Checker{Now: time.Now, Check: func(_ context.Context, s sources.Source) error {
		mu.Lock()
		checked = append(checked, s.Name)
		mu.Unlock()
		if s.Name == "paris-vc" {
			return errors.New("this server cannot connect to vc-paris.example.com:443")
		}
		return nil
	}}
	london, paris := vspherePlan("web01", 1), vspherePlan("db01", 1)
	london.VM.VCenter, paris.VM.VCenter = "https://vc-london.example.com/sdk", "https://vc-paris.example.com/sdk"
	plans := map[string]plan.Plan{"london.yaml": london, "paris.yaml": paris}
	d := &fakeDeps{set: londonAndParisSet(t)}
	b := Batch{VMs: []Entry{{Plan: "london.yaml"}, {Plan: "paris.yaml"}, {VM: "app01", SourceName: "paris-vc"}}}
	_, err := Check(context.Background(), d, b, nil, func(f string) (plan.Plan, error) { return plans[f], nil }, reach)
	r := refusals(t, err)
	if len(r) != 2 || !strings.Contains(r[0].Message, "entry 2 (paris.yaml)") || !strings.Contains(r[1].Message, "entry 3 (app01)") {
		t.Fatalf("refusals %v", r)
	}
	for _, m := range r {
		if !strings.Contains(m.Message, "paris-vc") {
			t.Errorf("the reason does not name the source: %s", m.Message)
		}
	}
	if len(d.checked) != 1 || d.checked[0].VM.VCenter != london.VM.VCenter || len(d.reqs) != 0 {
		t.Fatalf("checked %d plans and proposed %d entries; only the London plan should have been checked", len(d.checked), len(d.reqs))
	}
	if len(checked) != 2 {
		t.Fatalf("checked the sources %v; only the batch's own sources should be checked", checked)
	}
}
