package guestlink

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func sparseVolume(t *testing.T, size int64) *os.File {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(t.TempDir(), "vol"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return f
}

func fill(t *testing.T, f *os.File, off, n int64, b byte) {
	t.Helper()
	if _, err := f.WriteAt(bytes.Repeat([]byte{b}, int(n)), off); err != nil {
		t.Fatal(err)
	}
}

func isAll(t *testing.T, f *os.File, off, n int64, b byte) bool {
	t.Helper()
	got := make([]byte, n)
	if _, err := f.ReadAt(got, off); err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(got, bytes.Repeat([]byte{b}, int(n)))
}

func TestClearTailZeroesAGapUpToTwoGiBWholeAndNeverAWrittenByte(t *testing.T) {
	const MiB = 1 << 20
	f := sparseVolume(t, 8*MiB)
	fill(t, f, 0, 8*MiB, 0xAA)
	n, err := ClearTail(f, 8*MiB, 5*MiB+100)
	if err != nil || n != 3*MiB-100 {
		t.Fatalf("cleared %d, %v", n, err)
	}
	if !isAll(t, f, 0, 5*MiB+100, 0xAA) || !isAll(t, f, 5*MiB+100, 3*MiB-100, 0) {
		t.Fatal("a written byte changed, or the gap was not zeroed")
	}
}

func TestClearTailOfAGapOverTwoGiBZeroesTheFirstMiBAfterTheDataAndTheLastMiBOfTheVolume(t *testing.T) {
	const MiB = 1 << 20
	size := int64(5) << 30
	f := sparseVolume(t, size)
	fill(t, f, 10*MiB, 3*MiB, 0xAA)
	fill(t, f, size-2*MiB, 2*MiB, 0xBB)
	n, err := ClearTail(f, size, 10*MiB+MiB/2)
	if err != nil || n != 2*MiB {
		t.Fatalf("cleared %d, %v", n, err)
	}
	if !isAll(t, f, 10*MiB, MiB/2, 0xAA) || !isAll(t, f, 10*MiB+MiB/2, MiB, 0) || !isAll(t, f, 11*MiB+MiB/2, MiB+MiB/2, 0xAA) {
		t.Fatal("the written bytes or the area after them are wrong")
	}
	if !isAll(t, f, size-2*MiB, MiB, 0xBB) || !isAll(t, f, size-MiB, MiB, 0) {
		t.Fatal("only the last MiB of the volume is to be zeroed")
	}
}

func TestClearTailRefusesAWrittenSizeOfZeroOrOneThatDoesNotFit(t *testing.T) {
	f := sparseVolume(t, 4096)
	fill(t, f, 0, 4096, 0xAA)
	for _, written := range []int64{0, -1, 4097} {
		if _, err := ClearTail(f, 4096, written); err == nil {
			t.Fatalf("written %d was accepted", written)
		}
	}
	if _, err := ClearTail(f, 0, 10); err == nil {
		t.Fatal("a volume of unknown size was accepted")
	}
	if !isAll(t, f, 0, 4096, 0xAA) {
		t.Fatal("a refused clear changed the volume")
	}
}

func TestClearEndsZeroesTheFirstAndLastMiBAndLeavesTheMiddle(t *testing.T) {
	const MiB = 1 << 20
	f := sparseVolume(t, 6*MiB)
	fill(t, f, 0, 6*MiB, 0xAA)
	if err := ClearEnds(f, 6*MiB); err != nil {
		t.Fatal(err)
	}
	if !isAll(t, f, 0, MiB, 0) || !isAll(t, f, MiB, 4*MiB, 0xAA) || !isAll(t, f, 5*MiB, MiB, 0) {
		t.Fatal("the ends are not zero or the middle changed")
	}
	g := sparseVolume(t, MiB+MiB/2)
	fill(t, g, 0, MiB+MiB/2, 0xAA)
	if err := ClearEnds(g, MiB+MiB/2); err != nil || !isAll(t, g, 0, MiB+MiB/2, 0) {
		t.Fatalf("a small volume is zeroed whole: %v", err)
	}
}
