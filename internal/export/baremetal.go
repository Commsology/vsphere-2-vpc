package export

import (
	"fmt"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// TargetBareMetal is the Target of a manifest entry for a move onto a bare metal server.
const TargetBareMetal = "bare-metal"

// BareMetalFacts is what the manifest says of a bare metal move (spec 3.10). Every string passed the secret filter.
type BareMetalFacts struct {
	Profile  string `json:"profile"`
	Image    string `json:"image"`
	Licence  string `json:"licence,omitempty"`
	ServerID string `json:"serverId,omitempty"`
	// Reused says the move reinitialized a server that already existed; nothing was ordered and the tool never deletes it.
	Reused              bool        `json:"reused,omitempty"`
	HourlyUSD           float64     `json:"hourlyUsd,omitempty"`
	Ordered             *time.Time  `json:"ordered,omitempty"`
	Running             *time.Time  `json:"running,omitempty"`
	Deleted             *time.Time  `json:"deleted,omitempty"`
	ServerHours         float64     `json:"serverHours"`
	EstimatedUSD        float64     `json:"estimatedUsd,omitempty"`
	Drives              []DriveFact `json:"drives,omitempty"`
	DriverMode          string      `json:"driverMode,omitempty"`
	DriverPackages      []string    `json:"driverPackages,omitempty"`
	RAMRetried          bool        `json:"ramRetried"`
	RestartedDuringCopy bool        `json:"restartedDuringCopy"`
	ConsolePath         string      `json:"consolePath,omitempty"`
	PromptSeen          bool        `json:"promptSeen"`
	DriverLoadSeen      bool        `json:"driverLoadSeen"`
	KeptUntil           *time.Time  `json:"keptUntil,omitempty"`
}

// DriveFact is the server drive one source disk went to.
type DriveFact struct {
	Disk   string `json:"disk"`
	Drive  int    `json:"drive"`
	Path   string `json:"path,omitempty"`
	SizeGB int    `json:"sizeGB,omitempty"`
}

func at(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// drivesOf is the drive each source disk went to: the plan's choice, with the path the run from RAM found.
func drivesOf(rec store.Record) []DriveFact {
	var out []DriveFact
	if rec.Plan.Target.BareMetal == nil {
		return out
	}
	for _, m := range rec.Plan.Target.BareMetal.Disks {
		f := DriveFact{Disk: fmt.Sprint(m.DiskKey), Drive: m.Drive, SizeGB: m.DriveGB}
		if m.Disk != "" {
			f.Disk = m.Disk
		}
		for _, d := range rec.Plan.Disks {
			if m.Maps(d) {
				f.Disk = d.Name
			}
		}
		if rec.BareMetal != nil && m.Drive >= 0 && m.Drive < len(rec.BareMetal.Drives) {
			f.Path = rec.BareMetal.Drives[m.Drive].Path
		}
		out = append(out, f)
	}
	return out
}

func packageList(d *store.DriverRecord) []string {
	var out []string
	if d != nil {
		for _, p := range d.Packages {
			out = append(out, p.Name+" "+p.Version)
		}
	}
	return out
}

// bareMetalFacts is the facts of a bare metal move at now, or nil for any other move.
func bareMetalFacts(rec store.Record, now time.Time, redact func(string) string) *BareMetalFacts {
	b := rec.BareMetal
	if !rec.Plan.Target.IsBareMetal() || b == nil {
		return nil
	}
	f := &BareMetalFacts{
		Profile: redact(b.Profile), Image: redact(b.ImageName), Licence: redact(b.Licence), ServerID: redact(b.ServerID), Reused: b.Reused,
		Ordered: at(b.Ordered), Running: at(b.Running), Deleted: at(b.Deleted), ServerHours: b.ServerHours(now),
		Drives: drivesOf(rec), RAMRetried: b.RAMRetried, RestartedDuringCopy: b.RestartedDuringCopy,
		ConsolePath: redact(b.ConsolePath), PromptSeen: b.PromptSeen, DriverLoadSeen: b.DriverLoadSeen, KeptUntil: at(b.DeleteAt),
	}
	for i := range f.Drives {
		f.Drives[i].Disk, f.Drives[i].Path = redact(f.Drives[i].Disk), redact(f.Drives[i].Path)
	}
	if b.HourlyKnown {
		f.HourlyUSD = b.HourlyUSD
		f.EstimatedUSD, _ = b.EstimatedUSD(now)
	}
	if b.Driver != nil {
		f.DriverMode = redact(b.Driver.Mode)
		for _, p := range packageList(b.Driver) {
			f.DriverPackages = append(f.DriverPackages, redact(p))
		}
	}
	return f
}

// bareMetalLines is the summary's lines for a bare metal move; none for any other move.
func bareMetalLines(rec store.Record, now time.Time) []string {
	b := rec.BareMetal
	if !rec.Plan.Target.IsBareMetal() || b == nil {
		return nil
	}
	yes := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	l := []string{
		fmt.Sprintf("Target:     bare metal server, profile %s, image %s, licence %s", b.Profile, b.ImageName, b.Licence),
		fmt.Sprintf("Server:     %s, ordered %s, running %s, deleted %s", b.ServerID, utc(b.Ordered), utc(b.Running), utc(b.Deleted)),
	}
	if b.Reused {
		l[1] = fmt.Sprintf("Server:     %s, reused: the server already existed, so the move did not order it and the tool never deletes it", b.ServerID)
	}
	switch usd, ok := b.EstimatedUSD(now); {
	case b.Reused:
		l = append(l, fmt.Sprintf("Cost:       the server already exists and bills whether or not this move runs, so this move adds no server-hours of its own (%.2f server-hours)", b.ServerHours(now)))
	case ok:
		l = append(l, fmt.Sprintf("Cost:       USD %.2f an hour, %.2f server-hours, estimated USD %.2f (billed from the order until the delete)", b.HourlyUSD, b.ServerHours(now), usd))
	default:
		l = append(l, fmt.Sprintf("Cost:       price unknown, %.2f server-hours (billed from the order until the delete)", b.ServerHours(now)))
	}
	for _, d := range drivesOf(rec) {
		where := fmt.Sprintf("drive %d", d.Drive)
		if d.Path != "" {
			where += fmt.Sprintf(" (%s, %d GB)", d.Path, d.SizeGB)
		}
		l = append(l, fmt.Sprintf("Drive:      %s on %s", d.Disk, where))
	}
	if b.Driver != nil {
		l = append(l, fmt.Sprintf("Driver step: %s, kernel before %s, boots %s; added %s", b.Driver.Mode, b.Driver.KernelBefore, b.Driver.BootKernel, strings.Join(packageList(b.Driver), ", ")))
	} else {
		l = append(l, "Driver step: not needed")
	}
	retry := "no retry needed"
	if b.RAMRetried {
		retry = "needed its retry"
	}
	l = append(l, "Run from RAM: "+retry, "Restarted during copy: "+yes(b.RestartedDuringCopy))
	console := "none saved"
	if b.ConsolePath != "" {
		console = b.ConsolePath
	}
	l = append(l, fmt.Sprintf("Console:    %s; login prompt seen: %s; ionic load seen: %s", console, yes(b.PromptSeen), yes(b.DriverLoadSeen)))
	if !b.DeleteAt.IsZero() {
		l = append(l, "Kept until: "+utc(b.DeleteAt))
	}
	return l
}
