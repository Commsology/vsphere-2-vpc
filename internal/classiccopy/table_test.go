package classiccopy

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"
)

type img struct{ b []byte }

func newImg(size int) *img { return &img{make([]byte, size)} }

func (i *img) ReadAt(p []byte, off int64) (int, error) { return bytes.NewReader(i.b).ReadAt(p, off) }

func (i *img) ext4At(off int) { binary.LittleEndian.PutUint16(i.b[off+1080:], 0xEF53) }
func (i *img) xfsAt(off int)  { copy(i.b[off:], "XFSB") }

func (i *img) mbr(entries ...[3]uint32) { // type, start LBA, sectors
	i.b[510], i.b[511] = 0x55, 0xAA
	for n, e := range entries {
		o := 446 + 16*n
		i.b[o+4] = byte(e[0])
		binary.LittleEndian.PutUint32(i.b[o+8:], e[1])
		binary.LittleEndian.PutUint32(i.b[o+12:], e[2])
	}
}

func (i *img) gpt(sector int, parts ...[2]uint64) { // first LBA, last LBA
	i.b[510], i.b[511] = 0x55, 0xAA
	i.b[446+4] = 0xEE
	h := i.b[sector:]
	copy(h, "EFI PART")
	binary.LittleEndian.PutUint64(h[72:], 2)
	binary.LittleEndian.PutUint32(h[80:], 128)
	binary.LittleEndian.PutUint32(h[84:], 128)
	for n, p := range parts {
		e := i.b[sector*2+128*n:]
		e[0] = 0xAF // a type GUID that is not zero
		binary.LittleEndian.PutUint64(e[32:], p[0])
		binary.LittleEndian.PutUint64(e[40:], p[1])
	}
}

func TestReadTableMBR(t *testing.T) {
	d := newImg(1 << 20)
	d.mbr([3]uint32{0x83, 2048 / 512, 512}, [3]uint32{0x82, 1536 / 512 * 0, 0}, [3]uint32{0x83, 1024, 1024}, [3]uint32{0x05, 1, 1})
	d.ext4At(2048 / 512 * 512)
	d.xfsAt(1024 * 512)
	got, err := ReadTable(d, uint64(len(d.b)))
	if err != nil {
		t.Fatal(err)
	}
	want := []Part{{Start: 2048 / 512 * 512, Length: 512 * 512, FS: "ext4"}, {Start: 1024 * 512, Length: 1024 * 512, FS: "xfs"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestReadTableGPT(t *testing.T) {
	for _, sector := range []int{512, 4096} {
		d := newImg(1 << 22)
		d.gpt(sector, [2]uint64{256, 511}, [2]uint64{512, 1023})
		d.ext4At(256 * sector)
		got, err := ReadTable(d, uint64(len(d.b)))
		if err != nil {
			t.Fatalf("sector %d: %v", sector, err)
		}
		want := []Part{{Start: uint64(256 * sector), Length: uint64(256 * sector), FS: "ext4"}, {Start: uint64(512 * sector), Length: uint64(512 * sector), FS: ""}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("sector %d: got %+v want %+v", sector, got, want)
		}
	}
}

func TestReadTableWholeDiskFilesystem(t *testing.T) {
	d := newImg(1 << 20)
	d.xfsAt(0)
	got, err := ReadTable(d, uint64(len(d.b)))
	if err != nil || !reflect.DeepEqual(got, []Part{{Start: 0, Length: 1 << 20, FS: "xfs"}}) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestReadTableRefusesWhatItCannotTrust(t *testing.T) {
	blank := newImg(1 << 20)
	if _, err := ReadTable(blank, 1<<20); err == nil {
		t.Error("a disk with no table and no filesystem passed")
	}
	past := newImg(1 << 20)
	past.mbr([3]uint32{0x83, 100, 1 << 20}) // ends beyond the disk
	if _, err := ReadTable(past, 1<<20); err == nil {
		t.Error("a partition past the end of the disk passed")
	}
	bad := newImg(1 << 20)
	bad.b[510], bad.b[511] = 0x55, 0xAA
	bad.b[446+4] = 0xEE
	if _, err := ReadTable(bad, 1<<20); err == nil {
		t.Error("a protective MBR with no GPT header passed")
	}
}
