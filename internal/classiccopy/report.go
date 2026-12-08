package classiccopy

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
)

// ReportSuffix is added to the name of a disk's extents file to name its report file.
const ReportSuffix = ".report"

// PartReport is what the listing did with one partition. A partition read whole has Whole and Reason; one listed by its
// used blocks has Listed bytes, and Used, the bytes its superblock says the filesystem uses, when HasUsed. Checked says
// that e2fsck found the written copy clean; a copy it did not find clean is read whole, with Whole and Reason.
type PartReport struct {
	Start, Length uint64
	FS            string
	Listed, Used  uint64
	HasUsed       bool
	Whole         bool
	Reason        string
	Checked       bool
	Skipped       uint64 // bytes of unwritten inode tables left out of Listed: not read (a boot disk still writes zeros for those inside its first 64 GiB)
}

// DiskReport is what the copy of one source disk decided and did, so that it can be read after the worker is gone. Whole
// is a disk listed whole because no list could be built (Reason says why); otherwise Parts say what each partition did.
// WillWrite is the bytes the copy will write: WillCopy read from the source and WillZero zeros (the gaps of a boot disk's
// stock image area). Size is the bytes of the disk. Wrote, WroteZero (of Wrote, the zeros) and Seconds are set by the copy,
// and Copied says it finished.
type DiskReport struct {
	Source    string
	Size      uint64
	Parts     []PartReport
	Whole     bool
	Reason    string
	WillWrite uint64
	WillCopy  uint64
	WillZero  uint64
	Wrote     uint64
	WroteZero uint64
	Seconds   float64
	Copied    bool
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Line is the report as one plain line of the move log, for the disk the move calls name.
func (r DiskReport) Line(name string) string {
	var parts []string
	if r.Whole {
		parts = append(parts, "read whole: "+oneLine(r.Reason))
	}
	for _, p := range r.Parts {
		what := strings.TrimSpace(p.FS + " partition")
		switch {
		case p.Whole:
			parts = append(parts, fmt.Sprintf("%s at byte %d: read whole: %s", what, p.Start, oneLine(p.Reason)))
		case p.HasUsed:
			line := fmt.Sprintf("%s at byte %d: listed %d of %d used bytes", what, p.Start, p.Listed, p.Used)
			if p.Skipped > 0 {
				line += fmt.Sprintf(", did not read %d bytes of unwritten inode tables (a boot disk still writes zeros for those inside its first 64 GiB)", p.Skipped)
			}
			if p.Checked {
				line += ", fsck of the copy clean"
			}
			parts = append(parts, line)
		default:
			parts = append(parts, fmt.Sprintf("%s at byte %d: listed %d bytes", what, p.Start, p.Listed))
		}
	}
	will := fmt.Sprintf("will write %d bytes of %d", r.WillWrite, r.Size)
	if r.WillZero > 0 {
		will += fmt.Sprintf(" (%d copied from the source, %d zeroed)", r.WillCopy, r.WillZero)
	}
	parts = append(parts, will)
	if r.Copied {
		secs := strconv.FormatFloat(math.Round(r.Seconds*10)/10, 'f', -1, 64)
		wrote := fmt.Sprintf("wrote %d bytes", r.Wrote)
		if r.WroteZero > 0 {
			wrote += fmt.Sprintf(" (%d copied, %d zeroed)", r.Wrote-r.WroteZero, r.WroteZero)
		}
		parts = append(parts, fmt.Sprintf("%s in %s seconds", wrote, secs))
	}
	return "disk " + name + ": " + strings.Join(parts, "; ")
}

// WriteReport saves the report as one line of JSON, replacing the file at once.
func WriteReport(path string, r DiskReport) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadReport reads a report saved by WriteReport.
func ReadReport(path string) (DiskReport, error) {
	var r DiskReport
	b, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(b, &r)
}
