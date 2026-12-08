//go:build windows

package guestwin

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	fsctlCreateUsnJournal = 0x000900e7
	fsctlQueryUsnJournal  = 0x000900f4
	fsctlReadUsnJournal   = 0x000900bb
	fsctlDeleteUsnJournal = 0x000900f8

	usnDeleteFlagDelete = 1
	usnDeleteFlagNotify = 2 // wait until the deletion is complete

	journalMaxSize         = 32 << 20
	journalAllocationDelta = 4 << 20
)

type createUsnJournalData struct{ MaximumSize, AllocationDelta uint64 }

type deleteUsnJournalData struct {
	JournalID   uint64
	DeleteFlags uint32
}

type usnJournalDataV0 struct {
	JournalID                                 uint64
	FirstUSN, NextUSN, LowestValidUSN, MaxUSN int64
	MaximumSize, AllocationDelta              uint64
}

type readUsnJournalDataV1 struct {
	StartUSN          int64
	ReasonMask        uint32
	ReturnOnlyOnClose uint32
	Timeout           uint64
	BytesToWaitFor    uint64
	JournalID         uint64
	MinMajorVersion   uint16
	MaxMajorVersion   uint16
}

// NTFSVolumes lists the fixed volumes formatted NTFS, as drive letters with a colon.
func NTFSVolumes() ([]string, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range 26 {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p := windows.StringToUTF16Ptr(root)
		if windows.GetDriveType(p) != windows.DRIVE_FIXED {
			continue
		}
		fsName := make([]uint16, 32)
		if err := windows.GetVolumeInformation(p, nil, 0, nil, nil, nil, &fsName[0], uint32(len(fsName))); err != nil {
			continue
		}
		if windows.UTF16ToString(fsName) == "NTFS" {
			out = append(out, root[:2])
		}
	}
	return out, nil
}

func openVolume(vol string) (windows.Handle, error) {
	return windows.CreateFile(windows.StringToUTF16Ptr(`\\.\`+vol), windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
}

// QueryJournal reads the volume's USN journal state; active is false when the volume has no journal.
func QueryJournal(vol string) (j JournalData, active bool, err error) {
	h, err := openVolume(vol)
	if err != nil {
		return j, false, fmt.Errorf("open volume %s: %w", vol, err)
	}
	defer windows.CloseHandle(h)
	var d usnJournalDataV0
	var got uint32
	err = windows.DeviceIoControl(h, fsctlQueryUsnJournal, nil, 0, (*byte)(unsafe.Pointer(&d)), uint32(unsafe.Sizeof(d)), &got, nil)
	if errors.Is(err, windows.ERROR_JOURNAL_NOT_ACTIVE) || errors.Is(err, windows.ERROR_JOURNAL_DELETE_IN_PROGRESS) {
		return j, false, nil
	}
	if err != nil {
		return j, false, fmt.Errorf("query the USN journal of %s: %w", vol, err)
	}
	return JournalData{ID: d.JournalID, FirstUSN: d.FirstUSN, NextUSN: d.NextUSN}, true, nil
}

// journals makes and deletes journals the way `fsutil usn createjournal` and `deletejournal` do. The default size of 32
// MiB can wrap in a long outage, which is a gap and means a whole compare.
type journals struct{}

func (journals) Volumes() ([]string, error) { return NTFSVolumes() }

func (journals) Active(vol string) (bool, error) {
	_, active, err := QueryJournal(vol)
	return active, err
}

func (journals) Create(vol string) error {
	h, err := openVolume(vol)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	in := createUsnJournalData{MaximumSize: journalMaxSize, AllocationDelta: journalAllocationDelta}
	var got uint32
	return windows.DeviceIoControl(h, fsctlCreateUsnJournal, (*byte)(unsafe.Pointer(&in)), uint32(unsafe.Sizeof(in)), nil, 0, &got, nil)
}

func (journals) Delete(vol string) error {
	j, active, err := QueryJournal(vol)
	if err != nil || !active {
		return err
	}
	h, err := openVolume(vol)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	in := deleteUsnJournalData{JournalID: j.ID, DeleteFlags: usnDeleteFlagDelete | usnDeleteFlagNotify}
	var got uint32
	return windows.DeviceIoControl(h, fsctlDeleteUsnJournal, (*byte)(unsafe.Pointer(&in)), uint32(unsafe.Sizeof(in)), nil, 0, &got, nil)
}

// ReadJournal returns the change records of the volume from the USN, asking for version 2 records only.
func ReadJournal(vol string, id uint64, from int64) ([]UsnRecord, error) {
	h, err := openVolume(vol)
	if err != nil {
		return nil, fmt.Errorf("open volume %s: %w", vol, err)
	}
	defer windows.CloseHandle(h)
	var all []UsnRecord
	buf := make([]byte, 1<<20)
	for {
		in := readUsnJournalDataV1{StartUSN: from, ReasonMask: 0xFFFFFFFF, JournalID: id, MinMajorVersion: 2, MaxMajorVersion: 2}
		var got uint32
		if err := windows.DeviceIoControl(h, fsctlReadUsnJournal, (*byte)(unsafe.Pointer(&in)), uint32(unsafe.Sizeof(in)), &buf[0], uint32(len(buf)), &got, nil); err != nil {
			return nil, fmt.Errorf("read the USN journal of %s: %w", vol, err)
		}
		next, recs, err := ParseUsn(buf[:got])
		if err != nil {
			return nil, err
		}
		all = append(all, recs...)
		if len(recs) == 0 || next <= from {
			return all, nil
		}
		from = next
	}
}

// Checkpoints reads where every NTFS volume's journal stands now. A volume with no journal has no checkpoint.
func Checkpoints() ([]Checkpoint, error) {
	vols, err := NTFSVolumes()
	if err != nil {
		return nil, err
	}
	var out []Checkpoint
	for _, v := range vols {
		j, active, err := QueryJournal(v)
		if err != nil {
			return nil, err
		}
		if !active {
			continue
		}
		out = append(out, Checkpoint{Volume: v, JournalID: j.ID, NextUSN: j.NextUSN})
	}
	return out, nil
}

// FirstLooks reads each volume's journal from the checkpoint saved at the last stop. It says where to look first at a
// reboot and never replaces the compare.
func FirstLooks(saved []Checkpoint) ([]FirstLook, error) {
	var out []FirstLook
	for _, c := range saved {
		j, _, err := QueryJournal(c.Volume)
		if err != nil {
			return nil, err
		}
		if c.Gap(j) { // a volume whose journal is gone reads as the zero journal, which is a gap
			out = append(out, Look(c, j, nil))
			continue
		}
		recs, err := ReadJournal(c.Volume, j.ID, c.NextUSN)
		if err != nil {
			return nil, err
		}
		out = append(out, Look(c, j, recs))
	}
	return out, nil
}
