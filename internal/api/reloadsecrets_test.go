package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// A password that only a reloaded GOVC_URL holds (the process started without it) is hidden in an API answer and in a
// move record once the reload puts the set in force.
func TestAPasswordInAReloadedVCenterURLNeverLeavesTheAPI(t *testing.T) {
	const pw = "reloaded-url-pw-77"
	reloaded := map[string]string{"GOVC_URL": "https://admin:" + pw + "@vc.example/sdk", "GOVC_USERNAME": "admin", "GOVC_PASSWORD": "separate-vc-password", "GOVC_THUMBPRINT": "AA"}
	set, err := sources.Load(func(k string) string { return reloaded[k] }, func(string) ([]byte, error) { return nil, errors.New("no file") })
	if err != nil {
		t.Fatal(err)
	}
	quoted := "connect to https://admin:" + pw + "@vc.example/sdk refused"
	e := newEnv(t, 0)
	held := sources.NewHolder(nil)
	e.deps.Sources = held
	e.deps.Moves.ListVMs = func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error) { return nil, errors.New(quoted) }
	e.h = New(e.deps)
	held.Swap(set)
	rec := store.Record{ID: "m1", Plan: plan.Plan{Version: 1, VM: plan.Source{VCenter: "https://vc.example/sdk", MoRef: "vm-1"}, Target: plan.Target{Region: "eu-de"}},
		Warnings: []string{quoted}, Outcome: store.Outcome{Status: store.StatusFailed, Error: quoted}}
	if err := e.st.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"error answer": get(e.h, "/vsphere/vms").Body.String(), "move record": get(e.h, "/moves/m1").Body.String()} {
		if text == "" || strings.Contains(text, pw) {
			t.Errorf("the %s holds the password: %s", what, text)
		}
	}
}
