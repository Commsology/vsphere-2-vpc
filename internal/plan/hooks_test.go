package plan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hooksFolder(t *testing.T, names ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hooks")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestOldPlansLoadWithNoHooks(t *testing.T) {
	for _, name := range []string{"vsphere-cold.yaml", "vsphere-warm.yaml"} {
		p, err := Load("testdata/" + name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.Hooks != nil {
			t.Fatalf("%s: hooks %+v", name, p.Hooks)
		}
		if errs := p.CheckHooks(hooksFolder(t)); len(errs) != 0 {
			t.Fatalf("%s: %v", name, errs)
		}
		b, _ := Marshal(p)
		j, _ := json.Marshal(p)
		if strings.Contains(string(b), "hooks") || strings.Contains(string(j), "hooks") {
			t.Fatalf("%s: empty hooks written out", name)
		}
	}
}

func TestPlanReadsItsHooksSection(t *testing.T) {
	p := validPlan()
	p.Mode = ModeWarm
	b, _ := Marshal(p)
	b = append(b, []byte("hooks:\n  beforeFirstCopy: {name: drain-lb, timeout: 10m}\n  beforeStop: {name: stop-app}\n  afterAnswer: {name: smoke}\n  afterFallBack: {name: page}\n")...)
	got, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	h := got.Hooks
	if h == nil || h.BeforeFirstCopy == nil || h.BeforeFirstCopy.Name != "drain-lb" || h.BeforeFirstCopy.Timeout != "10m" ||
		h.BeforeStop.Name != "stop-app" || h.AfterAnswer.Name != "smoke" || h.AfterFallBack.Name != "page" {
		t.Fatalf("hooks %+v", h)
	}
	j, _ := json.Marshal(got)
	var back Plan
	if err := json.Unmarshal(j, &back); err != nil || back.Hooks.AfterAnswer.Name != "smoke" {
		t.Fatalf("json round trip: %v %+v", err, back.Hooks)
	}
}

func TestCheckHooksAcceptsInstalledHooks(t *testing.T) {
	p := validPlan()
	p.Mode = ModeWarm
	p.Hooks = &Hooks{BeforeFirstCopy: &HookRef{Name: "a", Timeout: "2h"}, BeforeStop: &HookRef{Name: "b"}, AfterAnswer: &HookRef{Name: "a"}}
	if errs := p.CheckHooks(hooksFolder(t, "a", "b")); len(errs) != 0 {
		t.Fatal(errs)
	}
}

func TestCheckHooksRefusesWhatIsNotInstalledOrUnsafe(t *testing.T) {
	dir := hooksFolder(t, "a")
	p := validPlan()
	p.Hooks = &Hooks{AfterAnswer: &HookRef{Name: "missing"}, AfterFallBack: &HookRef{Name: "../a"}}
	errs := p.CheckHooks(dir)
	if !hasCode(errs, "hook-not-installed") || !hasCode(errs, "hook-unsafe") || len(errs) != 2 {
		t.Fatalf("%v", errs)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	p.Hooks = &Hooks{AfterAnswer: &HookRef{Name: "a"}}
	if errs := p.CheckHooks(dir); !hasCode(errs, "hook-unsafe") {
		t.Fatalf("%v", errs)
	}
}

func TestCheckHooksRefusesATimeoutOverTwoHoursOrUnreadable(t *testing.T) {
	dir := hooksFolder(t, "a")
	for _, to := range []string{"2h1m", "soon", "-5m", "0s"} {
		p := validPlan()
		p.Hooks = &Hooks{AfterAnswer: &HookRef{Name: "a", Timeout: to}}
		if errs := p.CheckHooks(dir); !hasCode(errs, "hook-timeout-invalid") {
			t.Fatalf("timeout %q: %v", to, errs)
		}
	}
}

func TestCheckHooksAllowsBeforeStopOnAHyperVPlanThatLetsTheToolStopTheVM(t *testing.T) {
	dir := hooksFolder(t, "a")
	p := validPlan()
	p.Kind = SourceHyperV
	p.HyperV = &HyperV{VM: "web01", StopSource: true}
	p.Hooks = &Hooks{BeforeStop: &HookRef{Name: "a"}}
	if errs := p.CheckHooks(dir); len(errs) != 0 {
		t.Fatalf("%v", errs)
	}
	p.HyperV.StopSource = false
	if errs := p.CheckHooks(dir); !hasCode(errs, "hook-point-cold") {
		t.Fatalf("a Hyper-V plan that never stops the VM has no stop to run a hook before: %v", errs)
	}
	p.Kind, p.HyperV = SourceOVA, nil
	if errs := p.CheckHooks(dir); !hasCode(errs, "hook-point-cold") {
		t.Fatalf("%v", errs)
	}
}

func TestCheckHooksRefusesBeforeStopOnAColdPlan(t *testing.T) {
	dir := hooksFolder(t, "a")
	p := validPlan()
	p.Hooks = &Hooks{BeforeStop: &HookRef{Name: "a"}}
	if errs := p.CheckHooks(dir); !hasCode(errs, "hook-point-cold") {
		t.Fatalf("%v", errs)
	}
	p.Mode = ModeWarm
	if errs := p.CheckHooks(dir); len(errs) != 0 {
		t.Fatalf("%v", errs)
	}
}
