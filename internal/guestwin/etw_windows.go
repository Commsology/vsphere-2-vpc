//go:build windows

package guestwin

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Event Tracing for Windows calls. They are checked only in the lab (a Windows Server 2016 or later machine): the
// structure layouts follow evtrace.h and evntcons.h for 64-bit Windows, and the sizes that matter are checked at compile
// time below.

var (
	advapi32                = windows.NewLazySystemDLL("advapi32.dll")
	procStartTrace          = advapi32.NewProc("StartTraceW")
	procControlTrace        = advapi32.NewProc("ControlTraceW")
	procTraceSetInformation = advapi32.NewProc("TraceSetInformation")
	procOpenTrace           = advapi32.NewProc("OpenTraceW")
	procProcessTrace        = advapi32.NewProc("ProcessTrace")
	procCloseTrace          = advapi32.NewProc("CloseTrace")
)

const (
	wnodeFlagTracedGUID          = 0x00020000
	eventTraceFileModeSequential = 0x00000001
	eventTraceSystemLoggerMode   = 0x02000000 // a private, multiplexed system session: not the NT Kernel Logger
	eventTraceFlagDiskIO         = 0x00000100
	traceSystemTraceEnableFlags  = 4 // TraceSystemTraceEnableFlagsInfo
	clockSystemTime              = 2 // ClientContext: events are stamped with the system time, a FILETIME
	controlQuery                 = 0
	controlStop                  = 1
	controlUpdate                = 2
	controlFlush                 = 3
	errorWmiInstanceNotFound     = 4201
	processTraceModeEventRecord  = 0x10000000
	invalidProcessTraceHandle    = ^uint64(0)
)

// sessionGUID names the agent's session. It is not the NT Kernel Logger's guid.
var sessionGUID = windows.GUID{Data1: 0x7a3f1c8e, Data2: 0x2b44, Data3: 0x4d7a, Data4: [8]byte{0x9a, 0x51, 0x5c, 0x0e, 0x8d, 0x1b, 0x6f, 0x20}}

var diskIoGUID = windows.GUID{Data1: 0x3d6fa8d4, Data2: 0xfe05, Data3: 0x11d0, Data4: [8]byte{0x9d, 0xda, 0x00, 0xc0, 0x4f, 0xd7, 0xba, 0x7c}}

type wnodeHeader struct {
	BufferSize        uint32
	ProviderID        uint32
	HistoricalContext uint64
	TimeStamp         int64
	GUID              windows.GUID
	ClientContext     uint32
	Flags             uint32
}

type eventTraceProperties struct {
	Wnode               wnodeHeader
	BufferSize          uint32
	MinimumBuffers      uint32
	MaximumBuffers      uint32
	MaximumFileSize     uint32
	LogFileMode         uint32
	FlushTimer          uint32
	EnableFlags         uint32
	AgeLimit            int32
	NumberOfBuffers     uint32
	FreeBuffers         uint32
	EventsLost          uint32
	BuffersWritten      uint32
	LogBuffersLost      uint32
	RealTimeBuffersLost uint32
	LoggerThreadID      windows.Handle
	LogFileNameOffset   uint32
	LoggerNameOffset    uint32
}

// propsBuffer is the properties followed by the room the system writes the session and file names into.
type propsBuffer struct {
	eventTraceProperties
	loggerName [128]uint16
	logFile    [1024]uint16
}

const _ = uint(unsafe.Sizeof(eventTraceProperties{}) - 120) // EVENT_TRACE_PROPERTIES is 120 bytes
const _ = uint(120 - unsafe.Sizeof(eventTraceProperties{}))

func newProps() *propsBuffer {
	p := &propsBuffer{}
	p.Wnode.BufferSize = uint32(unsafe.Sizeof(*p))
	p.Wnode.Flags = wnodeFlagTracedGUID
	p.LoggerNameOffset = uint32(unsafe.Offsetof(p.loggerName))
	p.LogFileNameOffset = uint32(unsafe.Offsetof(p.logFile))
	return p
}

func (p *propsBuffer) setFile(file string) error {
	u, err := windows.UTF16FromString(file)
	if err != nil || len(u) > len(p.logFile) {
		return fmt.Errorf("the event file name %q is unusable", file)
	}
	copy(p.logFile[:], u)
	return nil
}

func status(r uintptr) error {
	if r == 0 {
		return nil
	}
	return syscall.Errno(r)
}

// etwSession is the agent's session, found by name.
type etwSession struct{}

// NewSession returns the session of the running system.
func NewSession() Session { return etwSession{} }

func (etwSession) Start(c SessionConfig) error {
	p := newProps()
	p.Wnode.GUID = sessionGUID
	p.Wnode.ClientContext = clockSystemTime
	p.BufferSize, p.MinimumBuffers, p.MaximumBuffers = c.BufferKB, c.MinBuffers, c.MaxBuffers
	p.MaximumFileSize, p.FlushTimer = c.MaxFileMB, c.FlushSeconds
	p.LogFileMode = eventTraceFileModeSequential | eventTraceSystemLoggerMode
	if err := p.setFile(c.File); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(c.Name)
	if err != nil {
		return err
	}
	var handle uint64
	r, _, _ := procStartTrace.Call(uintptr(unsafe.Pointer(&handle)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(p)))
	if err := status(r); err != nil {
		return fmt.Errorf("StartTrace: %w", err)
	}
	flags := [1]uint32{eventTraceFlagDiskIO}
	r, _, _ = procTraceSetInformation.Call(uintptr(handle), traceSystemTraceEnableFlags, uintptr(unsafe.Pointer(&flags[0])), unsafe.Sizeof(flags))
	if err := status(r); err != nil {
		_ = control(c.Name, controlStop, newProps())
		return fmt.Errorf("TraceSetInformation (disk I/O flag): %w", err)
	}
	return nil
}

func control(name string, code uint32, p *propsBuffer) error {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	r, _, _ := procControlTrace.Call(0, uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(p)), uintptr(code))
	return status(r)
}

func (etwSession) Stats() (Stats, error) {
	p := newProps()
	if err := control(SessionName, controlQuery, p); err != nil {
		if errors.Is(err, syscall.Errno(errorWmiInstanceNotFound)) {
			return Stats{}, ErrNoSession
		}
		return Stats{}, fmt.Errorf("ControlTrace query: %w", err)
	}
	return Stats{
		File:   windows.UTF16ToString(p.logFile[:]),
		Losses: Losses{Events: p.EventsLost, Buffers: p.LogBuffersLost, RealTime: p.RealTimeBuffersLost},
	}, nil
}

func (etwSession) Flush() error {
	if err := control(SessionName, controlFlush, newProps()); err != nil {
		return fmt.Errorf("ControlTrace flush: %w", err)
	}
	return nil
}

func (etwSession) Switch(file string) error {
	p := newProps()
	if err := p.setFile(file); err != nil {
		return err
	}
	if err := control(SessionName, controlUpdate, p); err != nil {
		return fmt.Errorf("ControlTrace update of the log file: %w", err)
	}
	return nil
}

func (etwSession) Stop() error {
	err := control(SessionName, controlStop, newProps())
	if errors.Is(err, syscall.Errno(errorWmiInstanceNotFound)) {
		return nil
	}
	return err
}

type eventHeader struct {
	Size          uint16
	HeaderType    uint16
	Flags         uint16
	EventProperty uint16
	ThreadID      uint32
	ProcessID     uint32
	TimeStamp     int64
	ProviderID    windows.GUID
	ID            uint16
	Version       uint8
	Channel       uint8
	Level         uint8
	Opcode        uint8
	Task          uint16
	Keyword       uint64
	ProcessorTime uint64
	ActivityID    windows.GUID
}

type eventRecord struct {
	Header            eventHeader
	ProcessorNumber   uint8
	Alignment         uint8
	LoggerID          uint16
	ExtendedDataCount uint16
	UserDataLength    uint16
	ExtendedData      unsafe.Pointer
	UserData          unsafe.Pointer
	UserContext       unsafe.Pointer
}

const _ = uint(unsafe.Sizeof(eventRecord{}) - 112) // EVENT_RECORD is 112 bytes
const _ = uint(112 - unsafe.Sizeof(eventRecord{}))

type eventTraceHeader struct {
	Size           uint16
	FieldTypeFlags uint16
	Type           uint8
	Level          uint8
	Version        uint16
	ThreadID       uint32
	ProcessID      uint32
	TimeStamp      int64
	GUID           windows.GUID
	ProcessorTime  uint64
}

type eventTrace struct {
	Header           eventTraceHeader
	InstanceID       uint32
	ParentInstanceID uint32
	ParentGUID       windows.GUID
	MofData          unsafe.Pointer
	MofLength        uint32
	ClientContext    uint32
}

type traceLogfileHeader struct {
	BufferSize         uint32
	Version            uint32
	ProviderVersion    uint32
	NumberOfProcessors uint32
	EndTime            int64
	TimerResolution    uint32
	MaximumFileSize    uint32
	LogFileMode        uint32
	BuffersWritten     uint32
	LogInstanceGUID    windows.GUID
	LoggerName         *uint16
	LogFileName        *uint16
	TimeZone           windows.Timezoneinformation
	BootTime           int64
	PerfFreq           int64
	StartTime          int64
	ReservedFlags      uint32
	BuffersLost        uint32
}

type eventTraceLogfile struct {
	LogFileName         *uint16
	LoggerName          *uint16
	CurrentTime         int64
	BuffersRead         uint32
	ProcessTraceMode    uint32
	CurrentEvent        eventTrace
	LogfileHeader       traceLogfileHeader
	BufferCallback      uintptr
	BufferSize          uint32
	Filled              uint32
	EventsLost          uint32
	EventRecordCallback uintptr
	IsKernelTrace       uint32
	Context             unsafe.Pointer
}

// consumer is the state of the one file being read. ProcessTrace calls back on its own thread and the callback takes no
// context, so the file being read is a package variable, held for the length of the read.
type consumer struct {
	skip, seen uint64
	fn         func(Event)
	err        error
}

var (
	consuming  sync.Mutex
	current    *consumer
	callbackMu sync.Once
	callback   uintptr
)

func eventCallback() uintptr {
	callbackMu.Do(func() { callback = syscall.NewCallback(onEvent) })
	return callback
}

func onEvent(r *eventRecord) uintptr {
	c := current
	c.seen++
	if c.seen <= c.skip || c.err != nil {
		return 0
	}
	var data []byte
	if r.UserData != nil {
		data = unsafe.Slice((*byte)(r.UserData), r.UserDataLength)
	}
	opcode := r.Header.Opcode
	if r.Header.ProviderID != diskIoGUID {
		opcode = 0 // another provider's event only moves the clock
	}
	e, err := DecodeDiskIo(opcode, r.Header.TimeStamp, data)
	if err != nil {
		c.err = err
		return 0
	}
	c.fn(e)
	return 0
}

type etwSource struct{}

// NewSource returns the reader of the session's files.
func NewSource() Source { return etwSource{} }

func (etwSource) Read(file string, skip uint64, fn func(Event)) (uint64, error) {
	if _, err := os.Stat(file); err != nil {
		return 0, err
	}
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return 0, err
	}
	consuming.Lock()
	defer consuming.Unlock()
	c := &consumer{skip: skip, fn: fn}
	current = c
	defer func() { current = nil }()
	lf := new(eventTraceLogfile)
	defer runtime.KeepAlive(lf)
	lf.LogFileName = name
	lf.ProcessTraceMode = processTraceModeEventRecord
	lf.EventRecordCallback = eventCallback()
	h, _, e := procOpenTrace.Call(uintptr(unsafe.Pointer(lf)))
	if uint64(h) == invalidProcessTraceHandle {
		return 0, fmt.Errorf("OpenTrace %s: %w", file, e)
	}
	handle := uint64(h)
	defer procCloseTrace.Call(uintptr(handle))
	r, _, _ := procProcessTrace.Call(uintptr(unsafe.Pointer(&handle)), 1, 0, 0)
	if err := status(r); err != nil {
		return 0, fmt.Errorf("ProcessTrace %s: %w", file, err)
	}
	if c.err != nil {
		return 0, c.err
	}
	return c.seen, nil
}
