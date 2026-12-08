//go:build !windows

package main

import (
	"crypto/tls"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

func TestTheServiceRunsTheAgentCommandLoopOnTheRunningSystem(t *testing.T) {
	s := guestlink.Settings{MoveID: "m-1", WorkerAddr: "10.1.2.3:9443"}
	cfg := agentConfig(s, tls.Certificate{})
	if cfg.Settings != s {
		t.Fatalf("settings %+v", cfg.Settings)
	}
	if cfg.Disks == nil || cfg.Mapper == nil || cfg.Tracker == nil || cfg.NewCutover == nil {
		t.Fatalf("the agent is missing a part of the system: %+v", cfg)
	}
}

func TestTheFirstCopyAndCompareCheckTheKernelListButTheFinalPassDoesNotFreezeAgain(t *testing.T) {
	cfg := agentConfig(guestlink.Settings{}, tls.Certificate{})
	running, ok := cfg.Mapper.(guestcopy.Verified)
	if !ok || running.Quiesce == nil || running.Bitmaps == nil {
		t.Fatalf("the first copy and the compare do not check the list against the bitmaps: %#v", cfg.Mapper)
	}
	frozen, ok := cfg.FinalMapper.(guestcopy.Verified)
	if !ok || frozen.Quiesce != nil || frozen.Bitmaps == nil {
		t.Fatalf("the final pass must check without a second freeze: %#v", cfg.FinalMapper)
	}
}
