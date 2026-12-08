//go:build windows

package guestwin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// The calls into Windows other than ETW. Like the ETW calls they are checked only in the lab.

// adminsOnlySDDL makes Administrators the owner and gives SYSTEM and Administrators full control, inherited by everything
// below, and nothing to anyone else.
const adminsOnlySDDL = "O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

type scm struct{}

func (scm) Create(name, display, exe string, args ...string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.CreateService(name, exe, mgr.Config{
		DisplayName: display,
		StartType:   mgr.StartAutomatic,
		Description: "Tracks disk writes and serves the worker for a warm move. Removed by `v2v-guest.exe uninstall`.",
	}, args...)
	if err != nil {
		return err
	}
	defer s.Close()
	again := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 2 * time.Second}
	return s.SetRecoveryActions([]mgr.RecoveryAction{again, again, again}, 86400)
}

func (scm) Start(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Start()
}

func (scm) Stop(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	st, err := s.Control(svc.Stop)
	if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return nil
	}
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(30 * time.Second); st.State != svc.Stopped; {
		if time.Now().After(deadline) {
			return errors.New("the service did not stop in 30 seconds")
		}
		time.Sleep(250 * time.Millisecond)
		if st, err = s.Query(); err != nil {
			return err
		}
	}
	return nil
}

func (scm) Delete(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Delete()
}

type files struct{}

func (files) Exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// MkdirNew creates the folder with its security descriptor in the same call, so there is no moment when it exists with
// another owner or a wider access list, and fails if it exists.
func (files) MkdirNew(path string) error {
	sd, err := windows.SecurityDescriptorFromString(adminsOnlySDDL)
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}

// CheckFolder reads the owner and access list of the folder and compares them with the expected ones, then walks
// everything below it without following links and checks each entry's owner and access list.
func (files) CheckFolder(path string) error {
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 || !fi.IsDir() {
		return errors.New("it is a link or not a folder")
	}
	if sddl, err := securityString(path); err != nil {
		return err
	} else if err := CheckProtectedSDDL(sddl); err != nil {
		return err
	}
	return filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == path {
			return nil
		}
		if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return fmt.Errorf("%s is a link or reparse point", p)
		}
		sddl, err := securityString(p)
		if err != nil {
			return err
		}
		if err := CheckEntrySDDL(sddl); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		return nil
	})
}

func securityString(path string) (string, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	return sd.String(), nil
}

// WriteFile makes a new file: an existing one is removed first and the new one is created exclusively, so a file is never
// written through a link or into something another user made.
func (files) WriteFile(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
func (files) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// inUse is true for the errors Windows gives when a file is a running program or open elsewhere.
func inUse(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}

func (files) Remove(path string) error {
	err := os.Remove(path)
	if err != nil && inUse(err) {
		return ErrInUse
	}
	return err
}

func (files) RemoveAll(path string) error {
	err := os.RemoveAll(path)
	if err != nil && inUse(err) {
		return ErrInUse
	}
	return err
}

// RemoveAfterExit asks Windows to delete the paths at the next restart (MoveFileEx with a null destination), which is the
// earliest it lets go of a running program. It takes no script and no path outside the data folder.
func (files) RemoveAfterExit(paths ...string) error {
	for _, p := range paths {
		if !UnderDir(DataDir, p) {
			return fmt.Errorf("%s is not under %s: refusing to remove it", p, DataDir)
		}
		u, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return err
		}
		if err := windows.MoveFileEx(u, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT); err != nil {
			return fmt.Errorf("schedule the removal of %s: %w", p, err)
		}
	}
	return nil
}

// SystemOptions are the install options for the running system, with binary as the per-move file.
func SystemOptions(binary []byte) Options {
	return Options{
		Dir:      DataDir,
		Binary:   binary,
		Services: scm{},
		FS:       files{},
		Session:  NewSession(),
		Journals: journals{},
		IsAdmin:  func() bool { return windows.GetCurrentProcessToken().IsElevated() },
		Version: func() (uint32, uint32, uint32) {
			v := windows.RtlGetVersion()
			return v.MajorVersion, v.MinorVersion, v.BuildNumber
		},
	}
}

// OpenLog opens the agent's log in the data folder, for the service, which has no console.
func OpenLog() (*os.File, error) {
	return os.OpenFile(filepath.Join(DataDir, "agent.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
}

// SystemConfig is the tracker's configuration for the running system: every physical disk, the real session and files,
// and a fence that writes a small file in the data folder and flushes it to the disk.
func SystemConfig() (Config, error) {
	disks, err := PhysicalDisks()
	if err != nil {
		return Config{}, err
	}
	fence := filepath.Join(DataDir, "fence")
	return Config{
		Dir:     DataDir,
		Disks:   disks,
		Session: NewSession(),
		Source:  NewSource(),
		Now:     func() int64 { return FileTime(time.Now()) },
		Fence: func() error {
			f, err := os.Create(fence)
			if err != nil {
				return err
			}
			if _, err := f.WriteString(strconv.FormatInt(time.Now().UnixNano(), 10)); err != nil {
				f.Close()
				return err
			}
			if err := f.Sync(); err != nil {
				f.Close()
				return err
			}
			return f.Close()
		},
		Sleep:        time.Sleep,
		PassTimeout:  10 * time.Second,
		RotateEvents: 200_000,
	}, nil
}

const ioctlDiskGetLengthInfo = 0x0007405C

// PhysicalDisks lists the whole physical disks, \\.\PhysicalDrive0 upwards, by number and size. They are opened for
// reading only, to ask their length.
func PhysicalDisks() ([]DiskInfo, error) {
	var disks []DiskInfo
	for n := uint32(0); n < 128; n++ {
		h, err := windows.CreateFile(windows.StringToUTF16Ptr(`\\.\PhysicalDrive`+strconv.Itoa(int(n))), windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
				continue
			}
			return nil, fmt.Errorf("open physical drive %d: %w", n, err)
		}
		var size int64
		var got uint32
		err = windows.DeviceIoControl(h, ioctlDiskGetLengthInfo, nil, 0, (*byte)(unsafe.Pointer(&size)), 8, &got, nil)
		windows.CloseHandle(h)
		if err != nil {
			return nil, fmt.Errorf("the length of physical drive %d: %w", n, err)
		}
		disks = append(disks, DiskInfo{Number: n, Size: uint64(size)})
	}
	if len(disks) == 0 {
		return nil, errors.New("no physical disk was found")
	}
	return disks, nil
}
