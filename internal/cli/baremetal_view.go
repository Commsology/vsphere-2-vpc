package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// driverResult is the network card driver step of a bare metal move in one word: "not needed" when the guest's kernel
// has the driver, "<mode> ok" when the step ran and the guest's boot kernel was checked to have the driver, and
// "<mode> fetched" when the packages were fetched but the check has not passed.
func driverResult(b *store.BareMetalRecord) string {
	switch {
	case b == nil:
		return ""
	case b.Driver == nil:
		return "not needed"
	case b.Driver.BootKernel != "":
		return b.Driver.Mode + " ok"
	}
	return b.Driver.Mode + " fetched"
}

// printBareMetal is the status lines of a move onto a bare metal server: the server, its profile, the drive each disk
// went to, the driver step, and the hours and cost so far. It prints nothing for any other move.
func printBareMetal(w io.Writer, v statusView) {
	rec := v.Record
	b := rec.BareMetal
	if !rec.Plan.Target.IsBareMetal() || b == nil {
		return
	}
	now := v.Now
	if now.IsZero() {
		now = time.Now()
	}
	profile := rec.Plan.Target.Profile
	if profile == "" {
		profile = b.Profile
	}
	kind := "bare metal server"
	if b.Reused {
		kind = "reused bare metal server"
	}
	fmt.Fprintf(w, "target: %s %s, profile %s, image %s\n", kind, dashed(b.ServerID), profile, dashed(b.ImageName))
	if t := rec.Plan.Target.BareMetal; t != nil {
		for _, m := range t.Disks {
			name := fmt.Sprintf("disk %d", m.DiskKey)
			if m.Disk != "" {
				name = m.Disk
			}
			for _, d := range rec.Plan.Disks {
				if m.Maps(d) {
					name = d.Name
				}
			}
			where := fmt.Sprintf("drive %d", m.Drive)
			if m.Drive >= 0 && m.Drive < len(b.Drives) {
				where += " (" + b.Drives[m.Drive].Path + ")"
			}
			fmt.Fprintf(w, "  %s on %s\n", name, where)
		}
	}
	if r := driverResult(b); r != "" {
		fmt.Fprintf(w, "network card driver step: %s\n", strings.Replace(r, " ok", ", verified", 1))
	}
	if b.Reused {
		fmt.Fprintf(w, "bare metal bill: the server already exists and bills whether or not this move runs, so this move adds no server-hours of its own (%.2f server-hours); the tool never deletes it\n", b.ServerHours(now))
		return
	}
	if b.Ordered.IsZero() {
		return
	}
	state := "so far"
	if !b.Deleted.IsZero() {
		state = "in all; the server is deleted"
	}
	if usd, ok := b.EstimatedUSD(now); ok {
		fmt.Fprintf(w, "bare metal bill: %.2f server-hours %s, estimated USD %.2f at USD %.2f an hour\n", b.ServerHours(now), state, usd, b.HourlyUSD)
	} else {
		fmt.Fprintf(w, "bare metal bill: %.2f server-hours %s, price unknown\n", b.ServerHours(now), state)
	}
}

func dashed(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
