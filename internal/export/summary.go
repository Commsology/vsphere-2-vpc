package export

import (
	"fmt"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func utc(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// Summary is a move record as plain text for a person to read. Times are UTC, RFC 3339.
func Summary(rec store.Record) string { return SummaryAt(rec, time.Now()) }

// SummaryAt is Summary with the time a bare metal server's hours so far are counted to.
func SummaryAt(rec store.Record, now time.Time) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	line("Move:       %s", rec.ID)
	// whose is the part of the Source line that names the source the move started on.
	whose := "source: " + NoSource
	if rec.Source != nil {
		whose = "source " + rec.Source.Name + ", " + rec.Source.Address
	}
	switch k := rec.Plan.SourceKind(); {
	case k == plan.SourceOVA && rec.Plan.OVA != nil:
		line("Source:     OVA file %s (%s)", rec.Plan.Redacted().OVA.URL, whose)
	case k == plan.SourceVeeam && rec.Plan.Backup != nil:
		line("Source:     Veeam machine %s, restore point %s (%s)", rec.Plan.Backup.Machine, rec.Plan.Backup.RestorePoint.ID, whose)
	case k == plan.SourceHyperV && rec.Plan.HyperV != nil:
		line("Source:     Hyper-V VM %s (%s) (%s)", rec.Plan.HyperV.VM, rec.Plan.HyperV.Host, whose)
	case k == plan.SourceOCPV && rec.Plan.OCPV != nil:
		line("Source:     OpenShift Virtualization VM %s (namespace %s) (%s)", rec.Plan.OCPV.VM, rec.Plan.OCPV.Namespace, whose)
	case k != plan.SourceVSphere:
		line("Source:     %s %s (%s)", k, rec.Plan.VM.Name, whose)
	case rec.Source != nil:
		line("Source:     vSphere VM %s (%s, %s)", rec.Plan.VM.Name, whose, rec.Plan.VM.MoRef)
	default:
		line("Source:     vSphere VM %s (%s, %s, %s)", rec.Plan.VM.Name, whose, rec.Plan.VM.VCenter, rec.Plan.VM.MoRef)
	}
	line("Mode:       %s", rec.Plan.Mode)
	for _, l := range bareMetalLines(rec, now) {
		line("%s", l)
	}
	by := rec.StartedBy
	if by == "" {
		by = "-"
	}
	line("Started by: %s", by)
	line("Started:    %s", utc(rec.Started))
	line("Ended:      %s", utc(rec.Ended))
	line("Status:     %s", rec.Outcome.Status)
	if rec.Outcome.FailedStep != "" || rec.Outcome.Error != "" {
		line("Failed step: %s", rec.Outcome.FailedStep)
		line("Error:      %s", rec.Outcome.Error)
		if rec.Outcome.ErrorCode != "" {
			line("Error code: %s", rec.Outcome.ErrorCode)
		}
	}

	if d, ok := moves.MeasuredStop(rec); ok {
		line("Measured stop:  %s", d.Round(time.Second))
	} else {
		line("Measured stop:  not measured")
	}
	if p := moves.PredictStop(rec); p.Known {
		line("Predicted stop: %s", p.Total.Round(time.Second))
	} else {
		line("Predicted stop: not predicted")
	}

	line("")
	line("Steps:")
	for _, s := range rec.Steps {
		d := "running"
		if !s.End.IsZero() {
			d = s.End.Sub(s.Start).Round(time.Second).String()
		}
		e := ""
		if s.Err != "" {
			e = " error: " + s.Err
		}
		line("  %s  %s%s", s.Name, d, e)
	}

	line("")
	line("Passes:")
	for _, p := range rec.Passes {
		line("  disk %s pass %d bytes %d rate %.0f B/s", p.Disk, p.Pass, p.Bytes, p.Rate)
	}

	line("")
	line("Ledger:")
	for _, e := range rec.Ledger.Entries {
		line("  %s %s %s %s", e.Type, e.Name, e.ID, e.State)
	}

	line("")
	line("Warnings:")
	for _, w := range rec.Warnings {
		line("  %s", w)
	}
	line("")
	line("Notes:")
	for _, n := range rec.Notes {
		line("  %s", n)
	}
	return b.String()
}
