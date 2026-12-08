package guestwin

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

// usnRecord builds a USN_RECORD_V2: RecordLength, MajorVersion, MinorVersion, FileReferenceNumber,
// ParentFileReferenceNumber, Usn, TimeStamp, Reason, SourceInfo, SecurityId, FileAttributes, FileNameLength and
// FileNameOffset (60 bytes), then the name in UTF-16
// (https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ns-winioctl-usn_record_v2).
func usnRecord(frn uint64, usn int64, reason uint32, name string, major uint16) []byte {
	n := utf16.Encode([]rune(name))
	length := (60 + 2*len(n) + 7) &^ 7
	b := make([]byte, length)
	binary.LittleEndian.PutUint32(b[0:], uint32(length))
	binary.LittleEndian.PutUint16(b[4:], major)
	binary.LittleEndian.PutUint64(b[8:], frn)
	binary.LittleEndian.PutUint64(b[24:], uint64(usn))
	binary.LittleEndian.PutUint32(b[40:], reason)
	binary.LittleEndian.PutUint16(b[56:], uint16(2*len(n)))
	binary.LittleEndian.PutUint16(b[58:], 60)
	for i, c := range n {
		binary.LittleEndian.PutUint16(b[60+2*i:], c)
	}
	return b
}

func usnOutput(next int64, recs ...[]byte) []byte {
	b := binary.LittleEndian.AppendUint64(nil, uint64(next))
	for _, r := range recs {
		b = append(b, r...)
	}
	return b
}

func TestUsnRecordsAreParsedWithTheNextUsn(t *testing.T) {
	out := usnOutput(900, usnRecord(0x5000000000012, 100, usnDataExtend, "a.txt", 2), usnRecord(77, 140, usnFileDelete, "bü.log", 2))
	next, recs, err := ParseUsn(out)
	if err != nil || next != 900 || len(recs) != 2 {
		t.Fatalf("%d %v %v", next, recs, err)
	}
	if recs[0].FRN != 0x5000000000012 || recs[0].USN != 100 || recs[0].Reason != usnDataExtend || recs[0].Name != "a.txt" || recs[1].Name != "bü.log" {
		t.Fatalf("%+v", recs)
	}
}

func TestAnEmptyReadReturnsOnlyTheNextUsn(t *testing.T) {
	next, recs, err := ParseUsn(usnOutput(42))
	if err != nil || next != 42 || len(recs) != 0 {
		t.Fatalf("%d %v %v", next, recs, err)
	}
}

func TestARecordOfAnotherVersionOrALengthPastTheBufferIsAnError(t *testing.T) {
	if _, _, err := ParseUsn(usnOutput(1, usnRecord(1, 1, 1, "x", 3))); err == nil {
		t.Fatal("a version 3 record must be refused")
	}
	b := usnOutput(1, usnRecord(1, 1, 1, "x", 2))
	if _, _, err := ParseUsn(b[:len(b)-8]); err == nil {
		t.Fatal("a truncated record must be refused")
	}
	if _, _, err := ParseUsn([]byte{1, 2}); err == nil {
		t.Fatal("a buffer without a next USN must be refused")
	}
}

func TestTheJournalHasAGapWhenItWasRecreatedOrTruncatedPastTheCheckpoint(t *testing.T) {
	c := Checkpoint{Volume: `C:`, JournalID: 7, NextUSN: 1000}
	if c.Gap(JournalData{ID: 7, FirstUSN: 900, NextUSN: 1500}) {
		t.Fatal("a journal that still holds the checkpoint has no gap")
	}
	if !c.Gap(JournalData{ID: 8, FirstUSN: 0, NextUSN: 1500}) {
		t.Fatal("a recreated journal is a gap")
	}
	if !c.Gap(JournalData{ID: 7, FirstUSN: 1001, NextUSN: 1500}) {
		t.Fatal("a truncated journal is a gap")
	}
}

func TestFirstLookListsFilesChangedInTheGapOnceEach(t *testing.T) {
	c := Checkpoint{Volume: `C:`, JournalID: 7, NextUSN: 1000}
	j := JournalData{ID: 7, FirstUSN: 0, NextUSN: 1500}
	recs := []UsnRecord{
		{FRN: 5, USN: 1100, Reason: usnDataExtend},
		{FRN: 5, USN: 1200, Reason: usnDataOverwrite},
		{FRN: 9, USN: 1300, Reason: usnSecurityChange}, // no data changed
		{FRN: 11, USN: 1400, Reason: usnFileCreate},
	}
	f := Look(c, j, recs)
	if f.Whole || len(f.Files) != 2 || f.Files[0] != 5 || f.Files[1] != 11 {
		t.Fatalf("%+v", f)
	}
}

func TestFirstLookOfAJournalWithAGapSaysTheWholeVolumeNeedsComparing(t *testing.T) {
	f := Look(Checkpoint{Volume: `C:`, JournalID: 7, NextUSN: 1000}, JournalData{ID: 9}, nil)
	if !f.Whole || f.Reason == "" {
		t.Fatalf("%+v", f)
	}
}
