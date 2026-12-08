package worker

import (
	"context"
	"strings"
	"testing"
)

func TestDevicesListsTheWorkersDisks(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return workerLsblk, nil })
	devs, err := s.Devices(context.Background())
	if err != nil || len(devs) != 7 {
		t.Fatalf("%v %d", err, len(devs))
	}
}

func TestFlushPassesTheDevicesAndFlushesBuffers(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "", nil })
	if err := s.Flush(context.Background(), []string{"vdb", "vdc"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "DEVS='/dev/vdb /dev/vdc'") || !strings.Contains(r.last(), "blockdev --flushbufs") {
		t.Errorf("flush script: %s", r.last())
	}
}
