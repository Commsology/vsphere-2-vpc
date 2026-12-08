package guesttrack

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// These tests need no kernel privileges: they cover the parts of the Linux implementation that only touch the folder.

func TestDiskRecordIsTheSizeOfStructDiskInTheProgram(t *testing.T) {
	if n := binary.Size(diskRecord{}); n != 24 {
		t.Fatalf("diskRecord is %d bytes, struct disk in bpf/trk.bpf.c is 24", n)
	}
}

func TestResumeWithNothingPinnedReportsNoTracker(t *testing.T) {
	if _, err := NewKernel().Resume(t.TempDir()); !errors.Is(err, ErrNoTracker) {
		t.Fatalf("err = %v, want ErrNoTracker", err)
	}
}

func TestResumeAfterAHalfFinishedAttachClearsItAndReportsNoTracker(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, "marks")
	if err := os.WriteFile(left, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewKernel().Resume(dir); !errors.Is(err, ErrNoTracker) {
		t.Fatalf("err = %v, want ErrNoTracker", err)
	}
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the half-made pin was left behind")
	}
}

func TestRemoveOfAFolderWithNoPinsIsFine(t *testing.T) {
	if err := NewKernel().Remove(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

func TestAttachRefusesNoDisksAndTooManyDisks(t *testing.T) {
	if _, err := NewKernel().Attach(t.TempDir(), Layout{}, nil); err == nil {
		t.Fatal("no disks must be refused")
	}
	if _, err := NewKernel().Attach(t.TempDir(), Layout{}, make([]Disk, maxDisks+1)); err == nil {
		t.Fatal("more disks than the program holds must be refused")
	}
}
