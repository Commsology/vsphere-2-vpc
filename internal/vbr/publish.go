// Copied from veeam-vpc-restore@14e0e58 internal/vbr/publish.go; changed: help codes on every error, Publish remembers which restore point a mount belongs to so WaitMounted can name it, a refusal VBR answered stays an AnsweredError.

package vbr

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Mount is a published restore point: an iSCSI target the worker logs in to.
type Mount struct {
	ID        string
	State     string
	Mode      string
	Port      int
	ServerIPs []string
	Disks     []MountDisk
}

// MountDisk is one disk offered by a mount.
type MountDisk struct {
	ID   string
	Name string
}

type mountJSON struct {
	MountState     string `json:"mountState"`
	ID             string `json:"id"`
	RestorePointID string `json:"restorePointId"`
	Info           struct {
		Mode       string   `json:"mode"`
		ServerPort int      `json:"serverPort"`
		ServerIPs  []string `json:"serverIps"`
		Disks      []struct {
			DiskID   string `json:"diskId"`
			DiskName string `json:"diskName"`
		} `json:"disks"`
	} `json:"info"`
}

func (m mountJSON) mount() Mount {
	out := Mount{ID: m.ID, State: m.MountState, Mode: m.Info.Mode, Port: m.Info.ServerPort, ServerIPs: m.Info.ServerIPs}
	for _, d := range m.Info.Disks {
		out.Disks = append(out.Disks, MountDisk{ID: d.DiskID, Name: d.DiskName})
	}
	return out
}

// Publish presents the named disks of a restore point as an iSCSI target open
// to one initiator address, and returns the mount id (the publish session id).
func (c *Client) Publish(ctx context.Context, restorePointID, allowedIP string, diskNames []string, reason string) (string, error) {
	body := map[string]any{
		"type":           "ISCSITarget",
		"restorePointId": restorePointID,
		"allowedIps":     []string{allowedIP},
		"reason":         reason,
	}
	if len(diskNames) > 0 {
		body["diskNames"] = diskNames
	}
	var s struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/dataIntegration/publish", nil, body, &s); err != nil {
		failed := help.Errorf("vbr-publish-failed", restorePointID, err)
		switch {
		case Answered(err):
			failed = &AnsweredError{Err: failed}
		case NotSent(err):
			failed = &NotSentError{Err: failed}
		}
		return "", failed
	}
	if s.ID == "" {
		return "", help.Errorf("vbr-publish-failed", restorePointID, "VBR accepted the request but returned no session id")
	}
	c.mu.Lock()
	if c.published == nil {
		c.published = map[string]string{}
	}
	c.published[s.ID] = restorePointID
	c.mu.Unlock()
	return s.ID, nil
}

// WaitMounted polls until the mount is Mounted. A publish takes 9 to 60 seconds (P-03, P-03c).
func (c *Client) WaitMounted(ctx context.Context, mountID string, timeout time.Duration) (Mount, error) {
	deadline := time.Now().Add(timeout)
	c.mu.Lock()
	rp := c.published[mountID]
	c.mu.Unlock()
	if rp == "" {
		rp = mountID
	}
	for {
		ms, err := listAll[mountJSON](ctx, c, "/api/v1/dataIntegration", nil)
		if err != nil {
			if ctx.Err() != nil {
				return Mount{}, err // already coded, and still wraps the context error
			}
			return Mount{}, help.Errorf("vbr-not-mounted", rp, timeout, err)
		}
		for _, m := range ms {
			if m.ID == mountID && m.MountState == "Mounted" {
				return m.mount(), nil
			}
		}
		var s struct {
			State  string `json:"state"`
			Result struct {
				Result  string `json:"result"`
				Message string `json:"message"`
			} `json:"result"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/sessions/"+url.PathEscape(mountID), nil, nil, &s); err == nil &&
			s.State == "Stopped" && s.Result.Result != "Success" {
			return Mount{}, help.Errorf("vbr-publish-failed", rp, s.Result.Message)
		}
		if time.Now().After(deadline) {
			return Mount{}, help.Errorf("vbr-not-mounted", rp, timeout, "it did not reach the Mounted state")
		}
		select {
		case <-ctx.Done():
			return Mount{}, help.Wrap("vbr-request-failed", ctx.Err())
		case <-time.After(c.PollInterval):
		}
	}
}

// Unpublish tells VBR to stop presenting the restore point.
func (c *Client) Unpublish(ctx context.Context, mountID string) error {
	if err := c.do(ctx, http.MethodPost, "/api/v1/dataIntegration/"+url.PathEscape(mountID)+"/unpublish", nil, nil, nil); err != nil {
		return help.Errorf("vbr-unpublish-failed", mountID, err)
	}
	return nil
}
