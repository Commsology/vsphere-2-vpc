// Package objectstore is the small part of IBM Cloud Object Storage that a Classic move by image export needs (spec
// docs/specs/2026-12-03-classic-sources.md, section 5.5): make a bucket of the move's own, list its objects, read the end of
// a VHD to learn the disk's size, and delete objects and the bucket. It speaks the S3 API with an IAM token that it gets from
// an API key. The key and the token are removed from every error.
//
// The worker reads the disks from the direct endpoint (DirectHost): only that one works from a VPC server (finding S-515). The
// control side calls the endpoint in Config, the public one by default, for the small calls here.
package objectstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/settings"
)

var (
	bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	keyRE    = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	regionRE = regexp.MustCompile(`^[a-z0-9-]{2,30}$`)
)

// Config says which Object Storage instance and region, and the key that reaches them.
type Config struct {
	Region string
	// InstanceID is the GUID of the Object Storage service instance that owns the move's bucket.
	InstanceID string
	// APIKey is an IBM Cloud API key with the Writer role on that instance. It is never shown or logged.
	APIKey string
	// Endpoint is the https address of the S3 API the control side calls; empty means the public regional endpoint.
	Endpoint string
	// IAMURL is the IAM address; empty means settings.DefaultIAMURL.
	IAMURL string
	// CAPEM, when set, is the certificate to trust (for tests).
	CAPEM string
}

// DirectHost is the host name the worker downloads from: the direct endpoint of a region.
func DirectHost(region string) string {
	return "s3.direct." + region + ".cloud-object-storage.appdomain.cloud"
}

// ExportURI is the address Classic's export call takes: cos://<region>/<bucket>/<object>.
func ExportURI(region, bucket, key string) string {
	return "cos://" + region + "/" + bucket + "/" + key
}

// Object is one object of a bucket.
type Object struct {
	Key  string
	Size int64
}

// Client calls one instance's S3 API.
type Client struct {
	http     *http.Client
	cfg      Config
	endpoint string
	iam      string

	mu      sync.Mutex
	token   string
	expires time.Time
}

// New checks cfg and prepares a client. It makes no call.
func New(cfg Config) (*Client, error) {
	if !regionRE.MatchString(cfg.Region) || cfg.InstanceID == "" || cfg.APIKey == "" {
		return nil, help.Errorf("object-store-settings-incomplete")
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://s3." + cfg.Region + ".cloud-object-storage.appdomain.cloud"
	}
	iam := cfg.IAMURL
	if iam == "" {
		iam = settings.DefaultIAMURL
	}
	for _, raw := range []string{endpoint, iam} {
		if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" {
			return nil, help.Errorf("object-store-url-invalid", raw)
		}
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.CAPEM)) {
			return nil, help.Errorf("object-store-url-invalid", "the certificate holds nothing usable")
		}
		tc.RootCAs = pool
	}
	return &Client{
		http: &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{TLSClientConfig: tc},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cfg: cfg, endpoint: strings.TrimRight(endpoint, "/"), iam: strings.TrimRight(iam, "/"),
	}, nil
}

func (c *Client) redact(s string) string {
	for _, k := range []string{c.cfg.APIKey, c.token} {
		if k != "" {
			s = strings.ReplaceAll(s, k, "[key]")
		}
	}
	return s
}

// Region is the region of the instance's bucket, which the worker reaches at DirectHost(Region()).
func (c *Client) Region() string { return c.cfg.Region }

// Token is an IAM access token for the key. It is kept until five minutes before it expires. The worker is given a fresh
// one for each disk, so a long copy never relies on one that has gone out of date.
func (c *Client) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires.Add(-5*time.Minute)) {
		return c.token, nil
	}
	form := url.Values{"grant_type": {"urn:ibm:params:oauth:grant-type:apikey"}, "apikey": {c.cfg.APIKey}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.iam+"/identity/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", help.Errorf("object-store-token-failed", c.redact(err.Error()))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", help.Errorf("object-store-token-failed", c.redact(err.Error()))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &out) != nil || out.AccessToken == "" {
		return "", help.Errorf("object-store-token-failed", "IAM answered HTTP "+strconv.Itoa(resp.StatusCode))
	}
	c.token, c.expires = out.AccessToken, time.Now().Add(time.Duration(out.ExpiresIn)*time.Second)
	return c.token, nil
}

// do sends one request and returns the status and body. The path is below the endpoint.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, header map[string]string) (int, []byte, error) {
	tok, err := c.Token(ctx)
	if err != nil {
		return 0, nil, err
	}
	target := c.endpoint + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return 0, nil, help.Errorf("object-store-request-failed", path, c.redact(err.Error()))
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, help.Errorf("object-store-request-failed", path, c.redact(err.Error()))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return 0, nil, help.Errorf("object-store-request-failed", path, c.redact(err.Error()))
	}
	return resp.StatusCode, body, nil
}

func (c *Client) failed(path string, status int, body []byte) error {
	text := string(body)
	if len(text) > 300 {
		text = text[:300]
	}
	return help.Errorf("object-store-request-failed", path, c.redact("HTTP "+strconv.Itoa(status)+": "+text))
}

func checkBucket(b string) error {
	if !bucketRE.MatchString(b) {
		return help.Errorf("object-store-name-invalid", "bucket", b)
	}
	return nil
}

func checkKey(k string) error {
	if !keyRE.MatchString(k) || strings.Contains(k, "..") || strings.HasPrefix(k, "/") {
		return help.Errorf("object-store-name-invalid", "object", k)
	}
	return nil
}

// CreateBucket makes a bucket in the instance. A bucket that the instance already owns is kept: a step that runs again must
// not fail on its own earlier work.
func (c *Client) CreateBucket(ctx context.Context, bucket string) error {
	if err := checkBucket(bucket); err != nil {
		return err
	}
	status, body, err := c.do(ctx, http.MethodPut, "/"+bucket, nil, map[string]string{"ibm-service-instance-id": c.cfg.InstanceID})
	if err != nil {
		return err
	}
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusConflict && strings.Contains(string(body), "BucketAlreadyOwnedByYou"):
		return nil
	}
	return c.failed("/"+bucket, status, body)
}

// List returns the objects of a bucket whose key starts with prefix.
func (c *Client) List(ctx context.Context, bucket, prefix string) ([]Object, error) {
	if err := checkBucket(bucket); err != nil {
		return nil, err
	}
	var out []Object
	after := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if after != "" {
			q.Set("continuation-token", after)
		}
		status, body, err := c.do(ctx, http.MethodGet, "/"+bucket, q, nil)
		if err != nil {
			return nil, err
		}
		if status == http.StatusNotFound {
			return out, nil // a bucket that is gone holds nothing
		}
		if status != http.StatusOK {
			return nil, c.failed("/"+bucket, status, body)
		}
		var res struct {
			Truncated bool   `xml:"IsTruncated"`
			Next      string `xml:"NextContinuationToken"`
			Contents  []struct {
				Key  string
				Size int64
			}
		}
		if err := xml.Unmarshal(body, &res); err != nil {
			return nil, help.Errorf("object-store-request-failed", "/"+bucket, "the listing could not be read")
		}
		for _, o := range res.Contents {
			out = append(out, Object{Key: o.Key, Size: o.Size})
		}
		if !res.Truncated || res.Next == "" {
			return out, nil
		}
		after = res.Next
	}
}

// DiskSize is the current size of the VHD disk in an object, read from the 512 byte footer at its end with one ranged read.
// qemu-img sizes a dynamic VHD from its geometry, which can be a little short; the current size in the footer is the disk's
// real size (finding S-515).
func (c *Client) DiskSize(ctx context.Context, bucket, key string) (int64, error) {
	if err := checkBucket(bucket); err != nil {
		return 0, err
	}
	if err := checkKey(key); err != nil {
		return 0, err
	}
	status, body, err := c.do(ctx, http.MethodGet, "/"+bucket+"/"+key, nil, map[string]string{"Range": "bytes=-512"})
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK && status != http.StatusPartialContent {
		return 0, c.failed("/"+bucket+"/"+key, status, body)
	}
	if len(body) < 512 {
		return 0, help.Errorf("classic-export-not-vhd", key)
	}
	foot := body[len(body)-512:]
	if string(foot[:8]) != "conectix" {
		return 0, help.Errorf("classic-export-not-vhd", key)
	}
	size := binary.BigEndian.Uint64(foot[48:56])
	if size == 0 || size > 1<<62 {
		return 0, help.Errorf("classic-export-not-vhd", key)
	}
	return int64(size), nil
}

// DeleteObject deletes an object. An object that is gone is not an error.
func (c *Client) DeleteObject(ctx context.Context, bucket, key string) error {
	if err := checkBucket(bucket); err != nil {
		return err
	}
	if err := checkKey(key); err != nil {
		return err
	}
	status, body, err := c.do(ctx, http.MethodDelete, "/"+bucket+"/"+key, nil, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound || status >= 200 && status < 300 {
		return nil
	}
	return c.failed("/"+bucket+"/"+key, status, body)
}

// DeleteBucket deletes an empty bucket. A bucket that is gone is not an error; a bucket that holds objects is.
func (c *Client) DeleteBucket(ctx context.Context, bucket string) error {
	if err := checkBucket(bucket); err != nil {
		return err
	}
	status, body, err := c.do(ctx, http.MethodDelete, "/"+bucket, nil, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound || status >= 200 && status < 300 {
		return nil
	}
	return c.failed("/"+bucket, status, body)
}
