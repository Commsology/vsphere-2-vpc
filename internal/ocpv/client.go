package ocpv

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Client talks to the API of one cluster.
type Client struct {
	http  *http.Client
	base  string
	host  string
	token string
	// poll is the wait between two reads while a call waits for the cluster; zero means two seconds.
	poll time.Duration
}

// New connects to the cluster in cfg. It does not contact the cluster. The certificate is checked unless cfg.InsecureTLS
// is set.
func New(cfg Config) (*Client, error) {
	if err := checkURL(cfg.URL); err != nil {
		return nil, err
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.InsecureTLS} //nolint:gosec // a lab setting the operator chose
	if cfg.CAPEM != "" || cfg.CAFile != "" {
		b, where := []byte(cfg.CAPEM), "the source's caPem"
		if cfg.CAPEM == "" {
			var err error
			if b, err = os.ReadFile(cfg.CAFile); err != nil {
				return nil, help.Errorf("ocpv-ca-file-unusable", cfg.CAFile, err)
			}
			where = cfg.CAFile
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return nil, help.Errorf("ocpv-ca-file-unusable", where, "it holds no certificate")
		}
		tc.RootCAs = pool
	}
	return &Client{
		http:  &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: tc}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		base:  strings.TrimRight(cfg.URL, "/"),
		host:  cfg.Host(),
		token: cfg.Token,
	}, nil
}

// dns1123Label is a name of at most 63 lowercase letters, digits and hyphens that starts and ends with a letter or digit.
var dns1123Label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// dns1123Subdomain is a PVC or DataVolume name: labels joined by dots, at most 253 characters.
var dns1123Subdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// ValidName refuses a namespace or VM name that is not a DNS-1123 label. what is "namespace" or "VM". Nothing else may
// reach a request address.
func ValidName(what, name string) error {
	if len(name) == 0 || len(name) > 63 || !dns1123Label.MatchString(name) {
		return help.Errorf("ocpv-name-invalid", what, name)
	}
	return nil
}

func validClaim(name string) error {
	if len(name) == 0 || len(name) > 253 || !dns1123Subdomain.MatchString(name) {
		return help.Errorf("ocpv-name-invalid", "volume claim", name)
	}
	return nil
}

// redact removes the token from a text.
func (c *Client) redact(s string) string {
	if c.token != "" {
		s = strings.ReplaceAll(s, c.token, "[token]")
	}
	return s
}

// errNotFound is a 404 from the API. The callers decide what it means.
var errNotFound error = notFoundError{}

type notFoundError struct{}

func (notFoundError) Error() string { return "HTTP 404" }

// errConflict is a 409 from the API: the object exists already.
var errConflict error = conflictError{}

type conflictError struct{}

func (conflictError) Error() string { return "HTTP 409" }

// get reads path (already built from checked names) and decodes the JSON answer into out. A 404 is errNotFound; every
// other failure is a coded error with the token removed.
func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, "", nil, out)
}

// do sends one request to path (already built from checked names) with the bearer token. A body is sent with its content
// type. A 404 is errNotFound and a 409 is errConflict; every other failure is a coded error with the token removed. out,
// when not nil, receives the JSON answer.
func (c *Client) do(ctx context.Context, method, path, contentType string, body []byte, out any) error {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return help.Errorf("ocpv-request-failed", c.host, c.redact(err.Error()))
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return help.Errorf("ocpv-request-failed", c.host, c.redact(err.Error()))
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return help.Errorf("ocpv-request-failed", c.host, c.redact(err.Error()))
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errNotFound
	case resp.StatusCode == http.StatusConflict:
		return errConflict
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return help.Errorf("ocpv-access-denied", c.host, resp.StatusCode, c.redact(path))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return help.Errorf("ocpv-request-failed", c.host, c.redact(method+" HTTP "+strconv.Itoa(resp.StatusCode)+" for "+path+": "+statusMessage(answer)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return help.Errorf("ocpv-output-unreadable", path, "not the JSON the tool expects")
	}
	return nil
}

// statusMessage is the message of a Kubernetes Status answer, cut short; empty when the body is anything else.
func statusMessage(body []byte) string {
	var s struct{ Message string }
	if json.Unmarshal(body, &s) != nil {
		return ""
	}
	if len(s.Message) > 300 {
		s.Message = s.Message[:300]
	}
	return s.Message
}
