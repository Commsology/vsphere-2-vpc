package guestwin

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
)

// The USN journal is a first look at a reboot and nothing more: it says which files changed while the agent was away,
// so the checksum compare can start with their blocks. It does not replace the compare. After a clean reboot it
// explained 76.6 % of the changed blocks, after a forced power-off 12.6 % (S-515 W3).

// Checkpoint is where one volume's USN journal stood when the agent stopped.
type Checkpoint struct {
	Volume    string `json:"volume"`
	JournalID uint64 `json:"journal_id"`
	NextUSN   int64  `json:"next_usn"`
}

// JournalData is what FSCTL_QUERY_USN_JOURNAL says about a volume's journal.
type JournalData struct {
	ID       uint64
	FirstUSN int64
	NextUSN  int64
}

// Gap says whether the journal cannot account for the time since the checkpoint: it was recreated, or it wrapped past the
// checkpoint (https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ns-winioctl-usn_journal_data_v0).
func (c Checkpoint) Gap(j JournalData) bool { return c.JournalID != j.ID || c.NextUSN < j.FirstUSN }

// Reason bits of a USN record that change what is stored.
const (
	usnDataOverwrite  = 0x00000001
	usnDataExtend     = 0x00000002
	usnDataTruncation = 0x00000004
	usnFileCreate     = 0x00000100
	usnFileDelete     = 0x00000200
	usnSecurityChange = 0x00000800
	usnDataChange     = usnDataOverwrite | usnDataExtend | usnDataTruncation | usnFileCreate
)

// UsnRecord is one change record of the journal.
type UsnRecord struct {
	FRN    uint64
	USN    int64
	Reason uint32
	Name   string
}

const usnRecordV2Fixed = 60

// ParseUsn reads the output of FSCTL_READ_USN_JOURNAL: the next USN to read, then version 2 records. The read is made
// with version 2 as the only version asked for.
func ParseUsn(b []byte) (next int64, recs []UsnRecord, err error) {
	if len(b) < 8 {
		return 0, nil, errors.New("a USN journal read of fewer than 8 bytes has no next USN")
	}
	next = int64(binary.LittleEndian.Uint64(b))
	for rest := b[8:]; len(rest) > 0; {
		if len(rest) < usnRecordV2Fixed {
			return 0, nil, errors.New("a USN record ends inside its fixed part")
		}
		length := int(binary.LittleEndian.Uint32(rest))
		if length < usnRecordV2Fixed || length > len(rest) {
			return 0, nil, fmt.Errorf("a USN record of %d bytes does not fit the %d bytes left", length, len(rest))
		}
		if major := binary.LittleEndian.Uint16(rest[4:]); major != 2 {
			return 0, nil, fmt.Errorf("a USN record of version %d, only version 2 was asked for", major)
		}
		nameLen, nameOff := int(binary.LittleEndian.Uint16(rest[56:])), int(binary.LittleEndian.Uint16(rest[58:]))
		if nameOff+nameLen > length {
			return 0, nil, errors.New("a USN record names a file past its own end")
		}
		units := make([]uint16, nameLen/2)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(rest[nameOff+2*i:])
		}
		recs = append(recs, UsnRecord{
			FRN:    binary.LittleEndian.Uint64(rest[8:]),
			USN:    int64(binary.LittleEndian.Uint64(rest[24:])),
			Reason: binary.LittleEndian.Uint32(rest[40:]),
			Name:   string(utf16.Decode(units)),
		})
		rest = rest[length:]
	}
	return next, recs, nil
}

// FirstLook is what the journal says about one volume for the time the agent was away.
type FirstLook struct {
	Volume string
	// Whole is true when the journal has a gap: the whole volume must be compared, with no first look.
	Whole  bool
	Reason string
	// Files are the file reference numbers whose data changed, each once, in journal order. The compare reads their
	// blocks first.
	Files []uint64
}

// Look turns the journal's records since the checkpoint into a first look.
func Look(c Checkpoint, j JournalData, recs []UsnRecord) FirstLook {
	f := FirstLook{Volume: c.Volume}
	if c.Gap(j) {
		f.Whole, f.Reason = true, "the USN journal was recreated or wrapped while the agent was away"
		return f
	}
	seen := map[uint64]bool{}
	for _, r := range recs {
		if r.Reason&usnDataChange != 0 && !seen[r.FRN] {
			seen[r.FRN] = true
			f.Files = append(f.Files, r.FRN)
		}
	}
	return f
}
