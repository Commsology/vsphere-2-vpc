package nbdagent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// discardChunk is the most one discard call covers, so a long range is a series of short calls.
const discardChunk = 64 << 30

// DiscardPast discards, on each drive, the range from its source size (rounded up to 1 MiB) up to the last MiB, which
// Prepare zeroed. Each spec is PATH=SOURCEBYTES. The range is past everything the copy writes, so it can run while the
// copy runs (#418). Every spec is checked before any drive is touched.
func DiscardPast(specs []string) error {
	return discardPast(specs, CheckDevice, driveSize, discardRange, discardChunk)
}

func discardPast(specs []string, check func(string) error, size func(string) (int64, error), discard func(path string, off, n int64) error, chunk int64) error {
	if len(specs) == 0 {
		return errors.New("no drive named")
	}
	type job struct {
		path     string
		from, to int64
	}
	var jobs []job
	for _, s := range specs {
		path, src, ok := strings.Cut(s, "=")
		n, err := strconv.ParseInt(src, 10, 64)
		if !ok || path == "" || err != nil || n < guardSize {
			return fmt.Errorf("%q is not DRIVE=SOURCEBYTES with a source of at least 1 MiB", s)
		}
		if err := check(path); err != nil {
			return err
		}
		total, err := size(path)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if total < 2*guardSize {
			return fmt.Errorf("%s: the drive is %d bytes, under 2 MiB", path, total)
		}
		jobs = append(jobs, job{path, (n + guardSize - 1) / guardSize * guardSize, total - guardSize})
	}
	for _, j := range jobs {
		for off := j.from; off < j.to; off += chunk {
			if err := discard(j.path, off, min(chunk, j.to-off)); err != nil {
				return fmt.Errorf("%s: %w", j.path, err)
			}
		}
	}
	return nil
}

func driveSize(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Seek(0, io.SeekEnd)
}
