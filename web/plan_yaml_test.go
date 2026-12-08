package web

import (
	"path/filepath"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// The files are written by planYaml.test.ts from fixed plans, so the page's download is checked against them. They are
// loaded with plan.Load, which `v2v move start` uses and which refuses fields it does not know.

func TestDownloadedPlanIsAFileV2vAccepts(t *testing.T) {
	p, err := plan.Load(filepath.Join("testdata", "plan.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceVSphere || p.Mode != plan.ModeWarm || p.VM.MoRef != "vm-42" {
		t.Errorf("source, mode or VM lost: %q %q %q", p.SourceKind(), p.Mode, p.VM.MoRef)
	}
	if len(p.VM.NICs) != 2 || !p.VM.NICs[0].Carried || p.VM.NICs[0].MAC != "00:50:56:aa:bb:cc" || len(p.VM.NICs[0].IPs) != 2 {
		t.Errorf("network cards lost: %+v", p.VM.NICs)
	}
	if got := p.Target.SecurityGroups; len(got) != 1 || got[0] != "v2v-sg" {
		t.Errorf("target security groups = %v", got)
	}
	if got := p.Worker.SecurityGroups; len(got) != 1 || got[0] != "v2v-sg" || !p.Worker.Prebuilt {
		t.Errorf("worker = %+v", p.Worker)
	}
	if p.Warm == nil || p.Warm.IntervalMinutes != 60 || p.Warm.StopWaitMinutes != 10 {
		t.Errorf("warm settings lost: %+v", p.Warm)
	}
	if len(p.Disks) != 2 || p.Disks[1].Role != plan.RoleData || p.Disks[0].SizeBytes != 32212254720 {
		t.Errorf("disks lost: %+v", p.Disks)
	}
	if errs := p.Check("10.0.0.0/24"); len(errs) != 0 {
		t.Errorf("v2v refuses the plan: %v", errs)
	}
}

func TestDownloadedVeeamPlanIsAFileV2vAccepts(t *testing.T) {
	p, err := plan.Load(filepath.Join("testdata", "plan-veeam.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if p.SourceKind() != plan.SourceVeeam || p.Mode != plan.ModeCold || p.Guest.Firmware != "efi" {
		t.Errorf("source, mode or firmware lost: %q %q %q", p.SourceKind(), p.Mode, p.Guest.Firmware)
	}
	if p.Backup == nil || p.Backup.RestorePoint.ID != "rp-new" || p.Backup.Malware.Reason != `drill: "known good"` || len(p.Backup.IgnoredDisks) != 1 {
		t.Errorf("backup lost: %+v", p.Backup)
	}
	if errs := p.Check("10.0.0.0/24"); len(errs) != 0 {
		t.Errorf("v2v refuses the plan: %v", errs)
	}
}
