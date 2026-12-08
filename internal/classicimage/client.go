// Package classicimage captures a Classic virtual server's disks into an image template, exports the template to Object
// Storage and deletes it again (spec docs/specs/2026-12-03-classic-sources.md, section 5.5, way I). It is separate from
// internal/classic, which never changes an image or an object: this package is the only place that makes those calls.
//
// Nothing here stops, starts or cancels a server. The delete is the DELETE verb on the template service only: a
// server's own object delete cancels the server, so no function of this package can reach one, and a test lists every
// request the package can make. IDs of servers and of templates are different types, so one cannot be passed for the other.
package classicimage

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// ServerID is the Classic id of a virtual server; ImageID is the id of an image template. They are not interchangeable.
type (
	ServerID int
	ImageID  int
)

const templateService = "SoftLayer_Virtual_Guest_Block_Device_Template_Group"

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	uriRE  = regexp.MustCompile(`^cos://[a-z0-9-]{2,30}/[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]/[A-Za-z0-9._/-]{1,200}$`)
)

// Client talks to the Classic REST API of one account for image templates.
type Client struct {
	http      *http.Client
	base      string
	host      string
	apiKey    string
	exportKey string
}

// New connects to the API in cfg. exportKey is the IBM Cloud API key that Classic uses to write into Object Storage; it is
// sent in the export call only. Neither key is in any error.
func New(cfg classic.Config, exportKey string) (*Client, error) {
	if cfg.URL == "" {
		cfg.URL = classic.DefaultURL
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, help.Errorf("classic-url-invalid", "the API is used over https only, with no user name, query or fragment")
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.CAPEM)) {
			return nil, help.Errorf("classic-url-invalid", "the source's caPem holds no certificate")
		}
		tc.RootCAs = pool
	}
	return &Client{
		http: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: tc},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		base: strings.TrimRight(cfg.URL, "/"), host: u.Host, apiKey: cfg.APIKey, exportKey: exportKey,
	}, nil
}

func (c *Client) redact(s string) string {
	for _, k := range []string{c.apiKey, c.exportKey} {
		if k != "" {
			s = strings.ReplaceAll(s, k, "[key]")
		}
	}
	return s
}

// BlockDevice is one block device of a virtual server.
type BlockDevice struct {
	// ID is the id of the block device, which the capture names; Device is its device number.
	ID        int
	Device    string
	SizeBytes int64
	// Swap is the swap disk, Metadata the 64 MB configuration disk and CD a mounted CD: none of them is data.
	Swap, Metadata, CD bool
}

// BlockDevices lists the block devices of a virtual server with their ids.
func (c *Client) BlockDevices(ctx context.Context, id ServerID) ([]BlockDevice, error) {
	var raw []struct {
		ID        int
		Device    string
		MountType string
		DiskImage struct {
			Capacity    float64
			Units       string
			Description string
		}
	}
	path := "/SoftLayer_Virtual_Guest/" + strconv.Itoa(int(id)) + "/getBlockDevices"
	q := url.Values{"objectMask": {"mask[id,device,mountType,diskImage[capacity,units,description]]"}}
	if err := c.send(ctx, http.MethodGet, path, q, "", &raw); err != nil {
		return nil, err
	}
	var out []BlockDevice
	for _, r := range raw {
		d := BlockDevice{ID: r.ID, Device: r.Device}
		switch strings.ToUpper(r.DiskImage.Units) {
		case "GB":
			d.SizeBytes = int64(r.DiskImage.Capacity) << 30
		case "MB":
			d.SizeBytes = int64(r.DiskImage.Capacity) << 20
		}
		d.CD = strings.EqualFold(r.MountType, "cd")
		d.Swap = strings.Contains(strings.ToUpper(r.DiskImage.Description), "SWAP")
		d.Metadata = !d.CD && d.SizeBytes == 64<<20 && r.Device != "0"
		out = append(out, d)
	}
	return out, nil
}

// Capture asks Classic to capture the named block devices of a virtual server into an image template called name. The server
// is stopped by Classic for the capture and starts again by itself (finding S-503: about 4 to 6 minutes). The call returns
// when Classic has queued the capture: FindImage says when it has ended.
func (c *Client) Capture(ctx context.Context, id ServerID, name, note string, devices []int) error {
	if !nameRE.MatchString(name) {
		return help.Errorf("classic-image-name-invalid", name)
	}
	if len(devices) == 0 {
		return help.Errorf("classic-image-no-disks")
	}
	type dev struct {
		ID int `json:"id"`
	}
	var ds []dev
	for _, d := range devices {
		ds = append(ds, dev{d})
	}
	body, err := json.Marshal(map[string]any{"parameters": []any{name, ds, note}})
	if err != nil {
		return err
	}
	var out json.RawMessage
	return c.send(ctx, http.MethodPost, "/SoftLayer_Virtual_Guest/"+strconv.Itoa(int(id))+"/createArchiveTransaction", nil, string(body), &out)
}

// Image is an image template of the account.
type Image struct {
	ID   ImageID
	Name string
	// Ready is true when no transaction of Classic's is working on the template any more: the capture has ended.
	Ready bool
}

// FindImage finds the account's image template with exactly this name.
func (c *Client) FindImage(ctx context.Context, name string) (Image, error) {
	if !nameRE.MatchString(name) {
		return Image{}, help.Errorf("classic-image-name-invalid", name)
	}
	filter, _ := json.Marshal(map[string]any{"privateBlockDeviceTemplateGroups": map[string]any{"name": map[string]any{"operation": name}}})
	var raw []struct {
		ID          int
		Name        string
		Transaction *struct{ ID int }
	}
	q := url.Values{"objectMask": {"mask[id,name,transaction[id]]"}, "objectFilter": {string(filter)}}
	if err := c.send(ctx, http.MethodGet, "/SoftLayer_Account/getPrivateBlockDeviceTemplateGroups", q, "", &raw); err != nil {
		return Image{}, err
	}
	for _, r := range raw {
		if r.Name == name {
			return Image{ID: ImageID(r.ID), Name: r.Name, Ready: r.Transaction == nil}, nil
		}
	}
	return Image{}, help.Errorf("classic-image-not-found", name)
}

// Export asks Classic to copy the template to uri, which is cos://<region>/<bucket>/<object path>. The call returns when
// Classic has queued the export; the objects appear some minutes later (finding S-515: about 7 minutes). Classic writes with
// the export key given to New.
func (c *Client) Export(ctx context.Context, id ImageID, uri string) error {
	if !uriRE.MatchString(uri) {
		return help.Errorf("classic-image-uri-invalid", uri)
	}
	body, err := json.Marshal(map[string]any{"parameters": []any{map[string]string{"uri": uri, "ibmApiKey": c.exportKey}}})
	if err != nil {
		return err
	}
	var done bool
	if err := c.send(ctx, http.MethodPost, "/"+templateService+"/"+strconv.Itoa(int(id))+"/copyToIcos", nil, string(body), &done); err != nil {
		return err
	}
	if !done {
		return help.Errorf("classic-action-refused", "copyToIcos", int(id))
	}
	return nil
}

// DeleteImage deletes an image template. A template that is already gone is not an error.
func (c *Client) DeleteImage(ctx context.Context, id ImageID) error {
	var done json.RawMessage
	err := c.send(ctx, http.MethodDelete, "/"+templateService+"/"+strconv.Itoa(int(id)), nil, "", &done)
	if help.CodeOf(err) == "classic-not-found" {
		return nil
	}
	return err
}

func (c *Client) send(ctx context.Context, method, path string, query url.Values, body string, out any) error {
	target := c.base + path + ".json"
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reqBody io.Reader
	if body != "" {
		reqBody = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reqBody)
	if err != nil {
		return help.Errorf("classic-request-failed", c.host, c.redact(err.Error()))
	}
	req.SetBasicAuth("apikey", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return help.Errorf("classic-request-failed", c.host, c.redact(err.Error()))
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return help.Errorf("classic-request-failed", c.host, c.redact(err.Error()))
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return help.Errorf("classic-not-found", strings.TrimPrefix(path, "/"))
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return help.Errorf("classic-access-denied", c.host, resp.StatusCode, path)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		var e struct{ Error string }
		_ = json.Unmarshal(answer, &e)
		if len(e.Error) > 300 {
			e.Error = e.Error[:300]
		}
		return help.Errorf("classic-request-failed", c.host, c.redact("HTTP "+strconv.Itoa(resp.StatusCode)+" for "+path+": "+e.Error))
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return help.Errorf("classic-output-unreadable", path)
	}
	return nil
}
