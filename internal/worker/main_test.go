package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

var stubs struct {
	sync.Mutex
	dir string
}

// The script tests spend their time waiting for bash and the stand-in tools to start, not on the processor, so more of
// them can overlap than there are cores. An explicit -parallel on the command line still wins.
func TestMain(m *testing.M) {
	flag.Parse()
	set := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "test.parallel" {
			set = true
		}
	})
	if !set {
		_ = flag.Set("test.parallel", itoa(2*runtime.NumCPU()))
	}
	// shared stand-in tools live here for the run only and are removed when the tests end
	if d, err := os.MkdirTemp("", "worker-stubs-"); err == nil {
		stubs.dir = d
	}
	code := m.Run()
	if stubs.dir != "" {
		_ = os.RemoveAll(stubs.dir)
	}
	os.Exit(code)
}

// writeStub writes an executable stand-in tool. It has the signature of os.WriteFile.
//
// Where the machine checks every new executable file before its first run (macOS with an endpoint agent does, at about
// half a second a file), writing the same stand-in again for each test costs more than the test. So a stand-in with a
// given content is written once per run and each test gets a hard link to it, which is a file the machine has
// already checked. The shared file is read-only, and a test that wants a different stand-in at the same path writes it
// through writeStub again, which replaces the link and never touches the shared file.
func writeStub(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if perm&0o100 == 0 || stubs.dir == "" || linkStub(path, data, perm) != nil {
		return os.WriteFile(path, data, perm)
	}
	return nil
}

// linkStub puts a hard link to the shared file for data at path. Any failure, such as the shared folder having been
// cleared while the tests run, is returned and the caller writes the file itself.
func linkStub(path string, data []byte, perm os.FileMode) error {
	sum := sha256.Sum256(append([]byte{byte(perm)}, data...))
	shared := filepath.Join(stubs.dir, hex.EncodeToString(sum[:]))
	stubs.Lock()
	defer stubs.Unlock()
	if fi, err := os.Stat(shared); err != nil || fi.Size() != int64(len(data)) {
		if err := os.MkdirAll(stubs.dir, 0o700); err != nil {
			return err
		}
		// a temporary name of its own, so a second test process writing the same stand-in never meets half a file
		f, err := os.CreateTemp(stubs.dir, "new-")
		if err != nil {
			return err
		}
		_, werr := f.Write(data)
		cerr := f.Close()
		if werr == nil && cerr == nil {
			werr = os.Chmod(f.Name(), perm&^0o222)
		}
		if werr == nil && cerr == nil {
			werr = os.Rename(f.Name(), shared)
		}
		if werr != nil || cerr != nil {
			_ = os.Remove(f.Name())
			return errors.Join(werr, cerr)
		}
	}
	_ = os.Remove(path)
	return os.Link(shared, path)
}
