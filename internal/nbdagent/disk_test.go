package nbdagent

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareZeroesFirstAndLastMiB(t *testing.T) {
	p := makeDrive(t, 5*mib, 0xFF)
	if err := prepare([]string{p}, noCheck); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if len(b) != 5*mib {
		t.Fatalf("size changed to %d", len(b))
	}
	if !bytes.Equal(b[:mib], make([]byte, mib)) || !bytes.Equal(b[4*mib:], make([]byte, mib)) {
		t.Fatal("first or last MiB not zero")
	}
	if !bytes.Equal(b[mib:4*mib], bytes.Repeat([]byte{0xFF}, 3*mib)) {
		t.Fatal("the middle was touched")
	}
}

func TestPrepareRefusesTinyDrive(t *testing.T) {
	p := makeDrive(t, mib+10, 0xFF)
	if err := prepare([]string{p}, noCheck); err == nil {
		t.Fatal("accepted a drive under 2 MiB")
	}
	if b, _ := os.ReadFile(p); !bytes.Equal(b, bytes.Repeat([]byte{0xFF}, mib+10)) {
		t.Fatal("a refused drive was changed")
	}
}

func TestWholeDiskCheck(t *testing.T) {
	sys := t.TempDir()
	mk := func(rel string) {
		if err := os.MkdirAll(filepath.Join(sys, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("nvme0n1")
	mk("nvme0n1p1")
	os.WriteFile(filepath.Join(sys, "nvme0n1p1", "partition"), []byte("1\n"), 0o644)
	mk("loop0")
	cases := []struct {
		name  string
		block bool
		want  bool
	}{
		{"nvme0n1", true, true},
		{"nvme0n1p1", true, false}, // a partition
		{"sdz", true, false},       // not in sysfs
		{"loop0", false, false},    // not a block device
		{"../nvme0n1", true, false},
		{"", true, false},
	}
	for _, c := range cases {
		err := wholeDisk(sys, c.name, c.block)
		if (err == nil) != c.want {
			t.Errorf("%q block=%v: err=%v, want ok=%v", c.name, c.block, err, c.want)
		}
	}
}

func TestOpenDriveRefusesRegularFileOnRealPath(t *testing.T) {
	p := makeDrive(t, 4*mib, 0)
	if err := CheckDevice(p); err == nil {
		t.Fatal("CheckDevice accepted a regular file")
	}
}
