package engine

import (
	"context"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// The source kind is its own field of a run: the helpers answer from the kind whatever step set the run uses (#461).
func TestRunSourceKindHelpersIgnoreStepSet(t *testing.T) {
	cases := []struct {
		kind                         string
		veeam, ova, hyperv, ocpv, no bool
	}{
		{plan.SourceVSphere, false, false, false, false, false},
		{plan.SourceVeeam, true, false, false, false, true},
		{plan.SourceOVA, false, true, false, false, true},
		{plan.SourceHyperV, false, false, true, false, true},
		{plan.SourceOCPV, false, false, false, true, true},
	}
	for _, c := range cases {
		for name, sd := range map[string]*stepSet{"cold": coldSteps, "bm cold": bmColdSteps, "bm warm": bmWarmSteps} {
			r := &run{e: &Engine{}, ctx: context.Background(), rec: store.Record{}, kind: c.kind, sd: sd}
			if r.veeam() != c.veeam || r.ova() != c.ova || r.hyperv() != c.hyperv || r.ocpv() != c.ocpv || r.noVCenter() != c.no {
				t.Errorf("kind %s under the %s steps: veeam %v ova %v hyperv %v ocpv %v noVCenter %v", c.kind, name, r.veeam(), r.ova(), r.hyperv(), r.ocpv(), r.noVCenter())
			}
		}
	}
}

// A bare metal step set does not make a move a vSphere one or any other kind, and the kind does not make it bare metal.
func TestRunBareMetalIsTheStepSetNotTheKind(t *testing.T) {
	r := &run{kind: plan.SourceOVA, sd: bmColdSteps}
	if !r.bareMetal() {
		t.Error("an OVA kind under the bare metal steps is a bare metal move")
	}
	r = &run{kind: plan.SourceOVA, sd: ovaSteps}
	if r.bareMetal() {
		t.Error("the OVA kind alone is not bare metal")
	}
}

func TestNewRunDefaultsToVSphereKind(t *testing.T) {
	if r := newRun(&Engine{}, context.Background(), Options{}, "x"); r.kind != plan.SourceVSphere {
		t.Errorf("kind = %q", r.kind)
	}
}
