// Package guestwin is the Windows side of the warm-move agent (spec docs/specs/2026-12-04-warm-agent.md, sections 4.2, 6
// and 8). It tracks every write to a whole physical disk from the kernel's own disk write events (ETW, the agent's own
// session writing to a file), installs the agent as a Windows service, and removes everything it made. The logic that
// does not call Windows is here without a build tag so it is tested on any system; the calls into Windows sit behind
// small interfaces and live in files that build only on Windows.
package guestwin

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// Opcodes of the DiskIo event class. A read is 10 and a write is 11; both carry the DiskIo_TypeGroup1 data
// (https://learn.microsoft.com/en-us/windows/win32/etw/diskio). Events complete at I/O completion time, which is why a
// mark taken from them follows the Linux rule: a write is marked after it has reached the disk.
const (
	OpcodeRead  = 10
	OpcodeWrite = 11
)

// typeGroup1Fixed is the part of DiskIo_TypeGroup1 the agent reads: DiskNumber, IrpFlags, TransferSize and a reserved
// field (4 bytes each), then ByteOffset (8 bytes).
const typeGroup1Fixed = 24

// Event is one disk event. Time is the event's own ETW timestamp as a Windows FILETIME (100 ns units since 1601), which is
// the clock the session is started with. Only a write (Write) changes data; any other event still moves the clock.
type Event struct {
	Time   int64
	Write  bool
	Disk   uint32
	Offset uint64
	Size   uint32
}

// DecodeDiskIo reads the user data of a DiskIo event of the given opcode. Events other than writes carry only their time:
// the agent does not need their data, and flush events have another layout.
func DecodeDiskIo(opcode uint8, time int64, data []byte) (Event, error) {
	e := Event{Time: time}
	if opcode != OpcodeWrite {
		return e, nil
	}
	if len(data) < typeGroup1Fixed {
		return e, fmt.Errorf("a disk write record of %d bytes ends inside its fixed part", len(data))
	}
	offset := int64(binary.LittleEndian.Uint64(data[16:]))
	if offset < 0 {
		return e, errors.New("a disk write record has a negative offset")
	}
	e.Write = true
	e.Disk = binary.LittleEndian.Uint32(data[0:])
	e.Size = binary.LittleEndian.Uint32(data[8:])
	e.Offset = uint64(offset)
	return e, nil
}

// FileTime converts a time to a Windows FILETIME, the clock the session stamps its events with (system time).
func FileTime(t time.Time) int64 {
	return (t.Unix()+11644473600)*10_000_000 + int64(t.Nanosecond())/100
}
