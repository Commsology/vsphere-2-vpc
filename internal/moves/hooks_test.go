package moves

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// installHook puts an executable file in the hooks folder of the harness's data directory.
func installHook(t *testing.T, dataDir, name string) {
	t.Helper()
	dir := filepath.Join(dataDir, "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

// A plan check reads the hooks folder under the data directory and refuses what the plan names wrongly.
func TestCheckPlanRefusesHooksThatAreNotInstalledOrNotAllowed(t *testing.T) {
	h := newHarness(t)
	d := h.deps()
	p, _, err := d.Propose(context.Background(), proposeRequest())
	if err != nil {
		t.Fatal(err)
	}
	installHook(t, h.dir, "drain-lb")
	p.Hooks = &plan.Hooks{BeforeFirstCopy: &plan.HookRef{Name: "drain-lb", Timeout: "5m"}}
	if _, err := d.CheckPlan(context.Background(), p); err != nil {
		t.Fatalf("an installed hook: %v", err)
	}
	for code, hooks := range map[string]*plan.Hooks{
		"hook-not-installed":   {AfterAnswer: &plan.HookRef{Name: "nope"}},
		"hook-unsafe":          {AfterAnswer: &plan.HookRef{Name: "../drain-lb"}},
		"hook-timeout-invalid": {AfterAnswer: &plan.HookRef{Name: "drain-lb", Timeout: "3h"}},
		"hook-point-cold":      {BeforeStop: &plan.HookRef{Name: "drain-lb"}},
	} {
		p.Hooks = hooks
		_, err := d.CheckPlan(context.Background(), p)
		if help.CodeOf(err) != code {
			t.Errorf("want %s, got %v (%q)", code, err, help.CodeOf(err))
		}
	}
}
