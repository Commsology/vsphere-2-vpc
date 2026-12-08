package classiccopy

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
)

func ext(o, l uint64) guestcopy.Extent { return guestcopy.Extent{Offset: o, Length: l} }

func TestStepsZeroTheGapsOnlyInTheStockImageAreaOfABootDisk(t *testing.T) {
	list := []guestcopy.Extent{ext(64<<10, 128<<10), ext(1*mib, 64<<10)}
	boot := Steps(list, 2*mib, true)
	want := []Step{{0, 64 << 10, true}, {64 << 10, 128 << 10, false}, {192 << 10, 1*mib - 192<<10, true}, {1 * mib, 64 << 10, false}, {1*mib + 64<<10, 1*mib - 64<<10, true}}
	if !reflect.DeepEqual(boot, want) {
		t.Fatalf("boot: got %+v", boot)
	}
	if got := Total(boot); got != 2*mib {
		t.Errorf("total %d", got)
	}
	data := Steps(list, 2*mib, false)
	if want := []Step{{64 << 10, 128 << 10, false}, {1 * mib, 64 << 10, false}}; !reflect.DeepEqual(data, want) {
		t.Fatalf("data: got %+v", data)
	}
	if got := Total(data); got != 192<<10 {
		t.Errorf("total %d", got)
	}
}

func TestStepsStopZeroingAtTheStockImageLimit(t *testing.T) {
	limit := uint64(StockImageBytes)
	steps := Steps([]guestcopy.Extent{ext(limit-64<<10, 64<<10), ext(limit+1<<30, 64<<10)}, limit+2<<30, true)
	var zeroed uint64
	for _, s := range steps {
		if s.Zero {
			zeroed += s.Length
			if s.Offset+s.Length > limit {
				t.Fatalf("zeros past the limit: %+v", s)
			}
		}
	}
	if zeroed != limit-64<<10 {
		t.Errorf("zeroed %d", zeroed)
	}
	if last := steps[len(steps)-1]; last.Zero || last.Offset != limit+1<<30 {
		t.Errorf("last step %+v", last)
	}
}

type memDst struct {
	b       []byte
	failAt  int64
	writes  int
	failErr error
}

func (m *memDst) WriteAt(p []byte, off int64) (int, error) {
	if m.failErr != nil && off >= m.failAt {
		return 0, m.failErr
	}
	m.writes++
	copy(m.b[off:], p)
	return len(p), nil
}

func TestCopyWritesExtentsAndZeroedGapsAndLeavesTheRestAlone(t *testing.T) {
	size := 2 * mib
	src := bytes.Repeat([]byte("s"), size)
	dst := &memDst{b: bytes.Repeat([]byte("x"), 3*mib)}
	steps := Steps([]guestcopy.Extent{ext(64<<10, 64<<10), ext(1*mib+64<<10, 64<<10)}, uint64(size), true)
	var last uint64
	w, err := Copy(bytes.NewReader(src), dst, steps, func(done uint64) { last = done })
	if err != nil {
		t.Fatal(err)
	}
	if w.Copied != 128<<10 || w.Zeroed != uint64(size)-128<<10 {
		t.Errorf("copied %d zeroed %d", w.Copied, w.Zeroed)
	}
	if last != Total(steps) || last != uint64(size) {
		t.Errorf("progress %d total %d", last, Total(steps))
	}
	for off := 0; off < size; off += 64 << 10 {
		want := byte(0)
		if off == 64<<10 || off == 1*mib+64<<10 {
			want = 's'
		}
		if dst.b[off] != want || dst.b[off+(64<<10)-1] != want {
			t.Fatalf("block at %d holds %q, want %q", off, dst.b[off], want)
		}
	}
	if dst.b[size] != 'x' || dst.b[3*mib-1] != 'x' {
		t.Error("bytes past the disk were written")
	}
}

func TestCopyOfADataDiskLeavesGapsUntouched(t *testing.T) {
	src := bytes.Repeat([]byte("s"), mib)
	dst := &memDst{b: bytes.Repeat([]byte("x"), mib)}
	if _, err := Copy(bytes.NewReader(src), dst, Steps([]guestcopy.Extent{ext(64<<10, 64<<10)}, mib, false), func(uint64) {}); err != nil {
		t.Fatal(err)
	}
	if dst.b[0] != 'x' || dst.b[64<<10] != 's' || dst.b[128<<10] != 'x' {
		t.Error("a gap was written or an extent was not")
	}
}

func TestCopyIsIdempotentAndWritesInLargeChunks(t *testing.T) {
	src := bytes.Repeat([]byte("s"), 8*mib)
	dst := &memDst{b: make([]byte, 8*mib)}
	steps := []Step{{0, 8 * mib, false}}
	for i := 0; i < 2; i++ {
		if _, err := Copy(bytes.NewReader(src), dst, steps, func(uint64) {}); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(src, dst.b) {
		t.Fatal("not copied")
	}
	if dst.writes != 4 { // two runs of two 4 MiB chunks
		t.Errorf("%d writes", dst.writes)
	}
}

func TestCopyNamesWhichSideFailed(t *testing.T) {
	src := bytes.Repeat([]byte("s"), mib)
	_, err := Copy(bytes.NewReader(src), &memDst{b: make([]byte, mib), failErr: errors.New("no space"), failAt: 0}, []Step{{0, mib, false}}, func(uint64) {})
	var we *WriteError
	if !errors.As(err, &we) {
		t.Fatalf("a write failure was %T %v", err, err)
	}
	_, err = Copy(bytes.NewReader(src[:100]), &memDst{b: make([]byte, mib)}, []Step{{0, mib, false}}, func(uint64) {})
	var re *ReadError
	if !errors.As(err, &re) {
		t.Fatalf("a short read was %T %v", err, err)
	}
}

func TestExtentsFileRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "list")
	want := []guestcopy.Extent{ext(0, 65536), ext(1<<40, 131072)}
	if err := WriteExtents(p, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadExtents(p)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if err := os.WriteFile(p, []byte("12 x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadExtents(p); err == nil {
		t.Error("a bad line was read")
	}
}
