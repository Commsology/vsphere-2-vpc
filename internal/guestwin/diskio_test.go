package guestwin

import (
	"encoding/binary"
	"testing"
)

// typeGroup1 builds the user data of a DiskIo read or write event, 64-bit layout: DiskNumber, IrpFlags, TransferSize and
// a reserved field (4 bytes each), ByteOffset (8), FileObject, Irp and HighResResponseTime (8 each), IssuingThreadId (4).
func typeGroup1(disk uint32, offset int64, size uint32) []byte {
	b := make([]byte, 52)
	binary.LittleEndian.PutUint32(b[0:], disk)
	binary.LittleEndian.PutUint32(b[4:], 0x43)
	binary.LittleEndian.PutUint32(b[8:], size)
	binary.LittleEndian.PutUint64(b[16:], uint64(offset))
	binary.LittleEndian.PutUint64(b[24:], 0xfffffa8000000000)
	binary.LittleEndian.PutUint32(b[48:], 4242)
	return b
}

func TestAWriteEventGivesDiskOffsetAndSize(t *testing.T) {
	e, err := DecodeDiskIo(OpcodeWrite, 1234, typeGroup1(2, 7<<20, 131072))
	if err != nil {
		t.Fatal(err)
	}
	if !e.Write || e.Time != 1234 || e.Disk != 2 || e.Offset != 7<<20 || e.Size != 131072 {
		t.Fatalf("%+v", e)
	}
}

func TestAReadEventIsNotAWrite(t *testing.T) {
	e, err := DecodeDiskIo(OpcodeRead, 99, typeGroup1(0, 0, 4096))
	if err != nil || e.Write || e.Time != 99 {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestOtherOpcodesCarryOnlyTheirTime(t *testing.T) {
	e, err := DecodeDiskIo(14, 55, nil) // flush: another layout, never a data change
	if err != nil || e.Write || e.Time != 55 || e.Size != 0 {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestAShortWriteRecordIsAnError(t *testing.T) {
	if _, err := DecodeDiskIo(OpcodeWrite, 1, typeGroup1(1, 0, 512)[:23]); err == nil {
		t.Fatal("want an error for a record that ends inside the fixed part")
	}
}

func TestANegativeOffsetIsAnError(t *testing.T) {
	if _, err := DecodeDiskIo(OpcodeWrite, 1, typeGroup1(1, -1, 512)); err == nil {
		t.Fatal("want an error")
	}
}
