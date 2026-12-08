package guesttrack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/cilium/ebpf"
)

func TestEmbeddedObjectIsPresent(t *testing.T) {
	if len(Object) < 1024 {
		t.Fatalf("embedded object is %d bytes: run `make guesttrack-object` and commit trk.o", len(Object))
	}
}

func TestEmbeddedObjectHasTwoIdenticalTracingProgramsAndTheFourMaps(t *testing.T) {
	spec, err := ebpf.LoadCollectionSpecFromReader(bytes.NewReader(Object))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"on_rq_a", "on_rq_b"} {
		p := spec.Programs[name]
		if p == nil {
			t.Fatalf("program %s missing", name)
		}
		if p.Type != ebpf.Tracing || p.AttachTo != "block_rq_complete" {
			t.Errorf("%s: type %v attach %q, want a tp_btf program on block_rq_complete", name, p.Type, p.AttachTo)
		}
	}
	a, b := spec.Programs["on_rq_a"], spec.Programs["on_rq_b"]
	if len(a.Instructions) != len(b.Instructions) {
		t.Errorf("the two programs differ: %d and %d instructions", len(a.Instructions), len(b.Instructions))
	}
	for _, name := range []string{"disks", "gen", "marks", "stats"} {
		m := spec.Maps[name]
		if m == nil || m.Type != ebpf.Array {
			t.Errorf("map %s missing or not an array", name)
		}
	}
}

func TestEmbeddedObjectIsBuiltFromTheCommittedSource(t *testing.T) {
	want, err := os.ReadFile("trk.o.sha256")
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	for _, f := range []string{"bpf/trk.bpf.c", "bpf/vmlinux_min.h"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		h.Write(b)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != strings.TrimSpace(string(want)) {
		t.Fatalf("trk.o was built from other source (stamp %s, source %s): run `make guesttrack-object` and commit trk.o and trk.o.sha256", strings.TrimSpace(string(want)), got)
	}
}
