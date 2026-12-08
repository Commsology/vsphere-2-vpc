package classiccopy

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Listing is what List found: how many bytes the copy will write and whether it had to take the whole disk.
type Listing struct {
	Total  uint64
	Whole  bool
	Report DiskReport
}

func sizeOf(f *os.File) (uint64, error) {
	end, err := f.Seek(0, 2)
	if err != nil || end <= 0 {
		return 0, fmt.Errorf("the size of %s cannot be read", f.Name())
	}
	return uint64(end), nil
}

// List plans the copy of the source device src and saves the extents to out. A source that cannot be opened or sized is a
// *ReadError; everything else that goes wrong while listing makes the list the whole disk (see Plan). fsck is what checks the
// copy afterwards; when it is not available, ext4 partitions are read whole.
func List(src string, boot bool, out string, fsck Fsck, logf func(string)) (Listing, error) {
	f, err := os.Open(src)
	if err != nil {
		return Listing{}, &ReadError{err}
	}
	defer f.Close()
	size, err := sizeOf(f)
	if err != nil {
		return Listing{}, &ReadError{err}
	}
	list, whole, report := Plan(src, f, size, fsck.Available(), logf)
	if err := WriteExtents(out, list); err != nil {
		return Listing{}, err
	}
	copied, zeroed := Split(Steps(list, size, boot))
	total := copied + zeroed
	report.Source, report.WillWrite, report.WillCopy, report.WillZero = filepath.Base(src), total, copied, zeroed
	if err := WriteReport(out+ReportSuffix, report); err != nil {
		return Listing{}, err
	}
	return Listing{Total: total, Whole: whole, Report: report}, nil
}

// Run copies the extents saved in extentsFile from src to dst and writes "write <before+done> <total>" to progressFile, at
// most once a second and at the end. dst is not truncated: bytes outside the steps stay as they were. Then each ext4
// partition that was copied by its list is checked with fsck; one that is not clean is copied whole, and logf says why.
func Run(src, dst string, boot bool, extentsFile, progressFile string, before, total uint64, fsck Fsck, logf func(string)) error {
	list, err := ReadExtents(extentsFile)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return &ReadError{err}
	}
	defer in.Close()
	size, err := sizeOf(in)
	if err != nil {
		return &ReadError{err}
	}
	out, err := os.OpenFile(dst, os.O_WRONLY, 0)
	if err != nil {
		return &WriteError{err}
	}
	defer out.Close()
	report := func(done uint64) {
		tmp := progressFile + ".tmp"
		if os.WriteFile(tmp, []byte(fmt.Sprintf("write %d %d\n", before+done, total)), 0o600) == nil {
			_ = os.Rename(tmp, progressFile)
		}
	}
	steps := Steps(list, size, boot)
	began := time.Now()
	last := began
	var done uint64
	tick := func(d uint64) {
		done = d
		if time.Since(last) >= time.Second {
			last = time.Now()
			report(d)
		}
	}
	w, err := Copy(in, out, steps, tick)
	if err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return &WriteError{err}
	}
	rep, repErr := ReadReport(extentsFile + ReportSuffix)
	if repErr == nil {
		for i, p := range rep.Parts {
			if p.FS != "ext4" || p.Whole {
				continue
			}
			err := fsck.Check(dst, p.Start, p.Length)
			if err == nil {
				rep.Parts[i].Checked = true
				continue
			}
			reason := fmt.Sprintf("fsck of the copy failed: %v; copied whole", err)
			logf(fmt.Sprintf("the ext4 partition at byte %d of %s: %s", p.Start, filepath.Base(dst), reason))
			base := done
			more, err := Copy(in, out, []Step{{p.Start, p.Length, false}}, func(d uint64) { tick(base + d) })
			w.Copied += more.Copied
			if err != nil {
				return err
			}
			if err := out.Sync(); err != nil {
				return &WriteError{err}
			}
			rep.Parts[i].Whole, rep.Parts[i].Reason, rep.Parts[i].Checked = true, reason, false
		}
	}
	report(done)
	if repErr == nil {
		rep.Wrote, rep.WroteZero, rep.Seconds, rep.Copied = w.Copied+w.Zeroed, w.Zeroed, time.Since(began).Seconds(), true
		_ = WriteReport(extentsFile+ReportSuffix, rep)
	}
	return nil
}
