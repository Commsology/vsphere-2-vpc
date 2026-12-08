// Copied from veeam-vpc-restore@14e0e58 internal/api/plans.go (chooseRestorePoint and parseRestorePointTime); changed: exported as ChooseRestorePoint in this package, an empty list is the no-restore-points error instead of a panic.

package vbr

import (
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// ChooseRestorePoint picks the restore point a request names from rps, which are newest first. An id wins over
// every other reading, so a point whose id looks like a date is still found. The notes say which point was
// chosen and why when the operator named latest-full or a date; an id or latest needs no explaining.
func ChooseRestorePoint(spec string, rps []RestorePoint) (RestorePoint, []help.Message, error) {
	if len(rps) == 0 {
		return RestorePoint{}, nil, help.Errorf("no-restore-points", "this machine")
	}
	chosen := func(rp RestorePoint, why string) (RestorePoint, []help.Message, error) {
		return rp, []help.Message{help.New("note-restore-point-chosen", rp.ID, rp.Type, rp.CreationTime.UTC().Format("2006-01-02 15:04:05 UTC"), why)}, nil
	}
	switch spec {
	case "", "latest":
		return rps[0], nil, nil
	case "latest-full":
		for _, rp := range rps {
			if strings.EqualFold(rp.Type, "Full") {
				return chosen(rp, "the newest full point")
			}
		}
		return RestorePoint{}, nil, help.Errorf("restore-point-no-full", rps[0].Name)
	}
	for _, rp := range rps {
		if rp.ID == spec {
			return rp, nil, nil
		}
	}
	if at, ok := parseRestorePointTime(spec); ok {
		for _, rp := range rps {
			if !rp.CreationTime.After(at) {
				return chosen(rp, "the newest point at or before "+spec)
			}
		}
		return RestorePoint{}, nil, help.Errorf("restore-point-none-before", rps[0].Name, spec, rps[len(rps)-1].CreationTime.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	return RestorePoint{}, nil, help.Errorf("restore-point-not-found", spec, rps[0].Name)
}

// parseRestorePointTime reads RFC 3339, or YYYY-MM-DD as the last instant of that day in UTC.
func parseRestorePointTime(spec string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, spec); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02", spec); err == nil {
		return t.Add(24*time.Hour - time.Nanosecond), true
	}
	return time.Time{}, false
}
