//go:build !windows

package worker

import (
	"bytes"
	"crypto/sha256"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// clearTail runs clear_tail from clear-tail.sh on a file that stands for a volume. blockdev is a stand-in that prints the
// file's size.
func clearTail(t *testing.T, vol string, written int64) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	bin := t.TempDir()
	if err := writeStub(filepath.Join(bin, "blockdev"), []byte("#!/usr/bin/env bash\nwc -c < \"$2\" | tr -d ' '\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := scripts.ReadFile("scripts/clear-tail.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", string(body)+"\nclear_tail \"$1\" \"$2\"\n", "bash", vol, strconv.FormatInt(written, 10))
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func sumRange(t *testing.T, path string, off, n int64) [32]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, n)
	if _, err := f.ReadAt(b, off); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func allZero(t *testing.T, path string, off, n int64) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, n)
	if _, err := f.ReadAt(b, off); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	return bytes.Equal(b, make([]byte, n))
}

// a volume of 64 MiB that held another disk: the written 60 MiB are the new disk, the rest is stale, and the last sector
// holds a backup GPT header.
func staleVolume(t *testing.T, size, written int64) string {
	t.Helper()
	vol := filepath.Join(t.TempDir(), "vol")
	body := bytes.Repeat([]byte{0xAA}, int(size))
	copy(body[:written], bytes.Repeat([]byte{0x55}, int(written)))
	copy(body[size-512:], "EFI PART")
	if err := os.WriteFile(vol, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return vol
}

func TestClearTailZeroesTheGapAndTheLastSectorAndLeavesTheWrittenBytes(t *testing.T) {
	const size, written = 64 * mib, 60*mib + 12345
	vol := staleVolume(t, size, written)
	before := sumRange(t, vol, 0, written)
	out, err := clearTail(t, vol, written)
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if !allZero(t, vol, written, size-written) {
		t.Error("the gap after the written bytes is not zero")
	}
	if !allZero(t, vol, size-512, 512) {
		t.Error("the last sector still holds the stale header")
	}
	if sumRange(t, vol, 0, written) != before {
		t.Error("written bytes changed")
	}
	if !strings.Contains(out, "cleared "+strconv.FormatInt(size-written, 10)) {
		t.Errorf("it did not say how much it cleared: %q", out)
	}
}

func TestClearTailTouchesOnlyTheTwoEndsOfAGapOverTwoGiB(t *testing.T) {
	const size, written = int64(5) << 30, int64(1) << 30
	vol := filepath.Join(t.TempDir(), "vol")
	f, err := os.Create(vol)
	if err != nil {
		t.Fatal(err)
	}
	for _, off := range []int64{written - mib, written, written + mib, 3 << 30, size - mib - 512, size - 512} {
		if _, err := f.WriteAt(bytes.Repeat([]byte{0xAA}, 512), off); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if out, err := clearTail(t, vol, written); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if !allZero(t, vol, written, mib) || !allZero(t, vol, size-mib, mib) {
		t.Error("an end was not cleared")
	}
	for _, off := range []int64{written - mib, written + mib, 3 << 30, size - mib - 512} {
		if allZero(t, vol, off, 512) {
			t.Errorf("bytes at %d were cleared, but they are in the middle of the gap or inside the written bytes", off)
		}
	}
}

func TestClearTailWritesNothingWhenTheDiskFillsTheVolume(t *testing.T) {
	const size = 4 * mib
	vol := staleVolume(t, size, size)
	before := sumRange(t, vol, 0, size)
	out, err := clearTail(t, vol, size)
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if sumRange(t, vol, 0, size) != before {
		t.Error("a volume the disk fills was changed")
	}
}

func TestClearTailRefusesAWrittenSizeBeyondTheVolume(t *testing.T) {
	vol := staleVolume(t, 4*mib, 4*mib)
	if out, err := clearTail(t, vol, 5*mib); err == nil {
		t.Fatalf("a written size past the volume was accepted: %s", out)
	}
}

// onVolume is what a fetch test's volume holds after a disk of the stub's size is written and what lies after it is cleared:
// the stubbed blockdev says every volume is 1000 bytes.
func onVolume(disk string) string { return disk + strings.Repeat("\x00", 1000-len(disk)) }

func TestClearTailRefusesAZeroWrittenSizeSoItNeverTakesTheWholeVolume(t *testing.T) {
	vol := staleVolume(t, 4*mib, 4*mib)
	before := sumRange(t, vol, 0, 4*mib)
	if out, err := clearTail(t, vol, 0); err == nil {
		t.Fatalf("a written size of 0 was accepted: %s", out)
	}
	if sumRange(t, vol, 0, 4*mib) != before {
		t.Error("the volume was changed")
	}
}
