// Copied from veeam-vpc-restore@14e0e58 internal/vbr/restorepoints.go; changed: help codes on every error, removed StartScan and ScanResult (never built), kept HasFinishedScan.

package vbr

import (
	"context"
	"net/url"
	"sort"
	"time"
)

// RestorePoint is one restore point of one machine.
type RestorePoint struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Type              string    `json:"type"`
	PlatformName      string    `json:"platformName"`
	GuestOSFamily     string    `json:"guestOsFamily"`
	MalwareStatus     string    `json:"malwareStatus"`
	CreationTime      time.Time `json:"creationTime"`
	BackupID          string    `json:"backupId"`
	AllowedOperations []string  `json:"allowedOperations"`
	OriginalSize      int64     `json:"originalSize"`
}

// ScannedInline says whether VBR's own scan of the point gave a verdict. VBR records a clean inline scan only in the
// restore point's malwareStatus, so Clean, Infected and Suspicious mean the point was scanned. NotScanned, Unknown,
// nothing and any other value mean it was not.
func (r RestorePoint) ScannedInline() bool {
	switch r.MalwareStatus {
	case "Clean", "Infected", "Suspicious":
		return true
	}
	return false
}

// RestorePointFilter narrows RestorePoints.
type RestorePointFilter struct {
	BackupID string
}

// RestorePoints lists restore points, newest first. It reads through
// /restorePoints because KubeVirt backups cannot be read by backup in PowerShell (P-01).
func (c *Client) RestorePoints(ctx context.Context, f RestorePointFilter) ([]RestorePoint, error) {
	q := url.Values{"orderColumn": {"CreationTime"}, "orderAsc": {"false"}}
	if f.BackupID != "" {
		q.Set("backupIdFilter", f.BackupID)
	}
	rps, err := listAll[RestorePoint](ctx, c, "/api/v1/restorePoints", q)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rps, func(i, j int) bool { return rps[i].CreationTime.After(rps[j].CreationTime) })
	return rps, nil
}

// VM is a machine that has restore points.
type VM struct {
	Name                 string    `json:"name"`
	BackupID             string    `json:"backupId"`
	Platform             string    `json:"platform"`
	GuestOSFamily        string    `json:"guestOsFamily"`
	RestorePoints        int       `json:"restorePoints"`
	LatestRestorePointID string    `json:"latestRestorePointId"`
	LatestRestorePoint   time.Time `json:"latestRestorePoint"`
}

// VMs lists the machines that have restore points, by the name VBR gives them.
func (c *Client) VMs(ctx context.Context) ([]VM, error) {
	rps, err := c.RestorePoints(ctx, RestorePointFilter{})
	if err != nil {
		return nil, err
	}
	byName := map[string]*VM{}
	var order []string
	for _, rp := range rps { // newest first, so the first seen is the latest
		v, ok := byName[rp.Name]
		if !ok {
			v = &VM{Name: rp.Name, BackupID: rp.BackupID, Platform: rp.PlatformName, GuestOSFamily: rp.GuestOSFamily,
				LatestRestorePointID: rp.ID, LatestRestorePoint: rp.CreationTime}
			byName[rp.Name] = v
			order = append(order, rp.Name)
		}
		v.RestorePoints++
	}
	sort.Strings(order)
	out := make([]VM, 0, len(order))
	for _, n := range order {
		out = append(out, *byName[n])
	}
	return out, nil
}

// Disk is one disk of a restore point.
type Disk struct {
	Name     string `json:"name"`
	UID      string `json:"uid"`
	Capacity int64  `json:"capacity"`
}

// RestorePointDisks lists the disks of a restore point, in the order VBR gives them.
func (c *Client) RestorePointDisks(ctx context.Context, restorePointID string) ([]Disk, error) {
	return listAll[Disk](ctx, c, "/api/v1/restorePoints/"+url.PathEscape(restorePointID)+"/disks", nil)
}

type taskSession struct {
	ScanType       string `json:"scanType"`
	ScanState      string `json:"scanState"`
	ScanResult     string `json:"scanResult"`
	RestorePointID string `json:"restorePointId"`
}

// FinishedScans returns the ids of every restore point that has a finished antivirus scan that gave a verdict (Clean,
// Infected or Suspicious), in one call to VBR. It reads GET /api/v1/taskSessions limited to antivirus scans, the call
// helper finding P-07 tested, so it does not page through every task session. A scan that failed, was cancelled, was
// inconclusive or has no result found nothing out and does not count. An inline scan during the backup has no task
// session here; it is recorded in the restore point's malwareStatus, which RestorePoint.ScannedInline reads.
func (c *Client) FinishedScans(ctx context.Context) (map[string]bool, error) {
	ts, err := listAll[taskSession](ctx, c, "/api/v1/taskSessions", url.Values{"scanTypeFilter": {"Antivirus"}})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, t := range ts {
		if t.ScanState != "Finished" || t.RestorePointID == "" {
			continue
		}
		switch t.ScanResult {
		case "Clean", "Infected", "Suspicious":
			out[t.RestorePointID] = true
		}
	}
	return out, nil
}

// HasFinishedScan says whether a finished antivirus scan exists for the restore point.
func (c *Client) HasFinishedScan(ctx context.Context, restorePointID string) (bool, error) {
	scans, err := c.FinishedScans(ctx)
	return scans[restorePointID], err
}
