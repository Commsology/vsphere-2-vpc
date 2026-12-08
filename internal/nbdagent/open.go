package nbdagent

import (
	"fmt"
	"io"
	"os"
)

func openDrive(d Drive) (*drive, error) {
	mode := os.O_RDWR
	if d.ReadOnly {
		mode = os.O_RDONLY
	}
	f, err := os.OpenFile(d.Path, mode, 0)
	if err != nil {
		return nil, err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", d.Path, err)
	}
	if d.Boot && size < 2*guardSize {
		f.Close()
		return nil, fmt.Errorf("%s: a boot drive under 2 MiB", d.Path)
	}
	if size <= 0 {
		f.Close()
		return nil, fmt.Errorf("%s: empty", d.Path)
	}
	return &drive{Drive: d, f: f, w: f, sync: f.Sync, size: uint64(size), cl: f}, nil
}
