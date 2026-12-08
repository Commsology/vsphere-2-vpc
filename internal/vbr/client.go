// Copied from veeam-vpc-restore@14e0e58 internal/vbr/client.go; changed: help codes on every error, the password is never quoted in an error (a login refusal is redacted), removed ErrNotImplemented, New names the missing VBR_URL by code, an HTTP refusal is an AnsweredError.

// Package vbr is a small client for the Veeam Backup & Replication REST API
// (version 1.3-rev2), covering what a move from a backup needs.
package vbr

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const apiVersion = "1.3-rev2"

// Config says how to reach VBR. The password is held in memory only.
type Config struct {
	BaseURL     string
	Username    string
	Password    string
	InsecureTLS bool   // accept VBR's self-signed certificate
	CAFile      string // or trust this CA
	// CAPEM, when set, is the certificate to trust, given inline by a source of the sources file; it wins over CAFile.
	CAPEM string
}

// Client talks to one VBR server.
type Client struct {
	cfg  Config
	http *http.Client

	// PollInterval is the wait between polls of a publish session. PageSize is the page size of list calls.
	PollInterval time.Duration
	PageSize     int

	mu        sync.Mutex
	access    string
	refresh   string
	published map[string]string // mount id to restore point id, for messages
}

// failf makes the error of a failed call to VBR. It keeps %w errors, such as a cancelled context, in its chain.
func failf(format string, args ...any) error {
	return help.Wrap("vbr-request-failed", fmt.Errorf(format, args...))
}

// AnsweredError marks a failure where VBR replied with an HTTP refusal, so the request was seen and refused.
// A failure with no reply (a dropped connection, a timeout, a cancelled call) is not one: VBR may have acted.
type AnsweredError struct{ Err error }

func (e *AnsweredError) Error() string { return e.Err.Error() }
func (e *AnsweredError) Unwrap() error { return e.Err }

// NotSentError marks a failure where VBR cannot have acted on the request: the login the call needs failed, so the
// request was never sent, or VBR refused it as unauthorised and the new login failed.
type NotSentError struct{ Err error }

func (e *NotSentError) Error() string { return e.Err.Error() }
func (e *NotSentError) Unwrap() error { return e.Err }

// NotSent says whether err is a failure before the request was sent.
func NotSent(err error) bool {
	var n *NotSentError
	return errors.As(err, &n)
}

// Answered says whether err is a refusal VBR answered with.
func Answered(err error) bool {
	var a *AnsweredError
	return errors.As(err, &a)
}

// New builds a client. It does not contact the server.
func New(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		return nil, help.Errorf("vbr-settings-incomplete", "VBR_URL")
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.InsecureTLS {
		tc.InsecureSkipVerify = true
	}
	if cfg.CAPEM != "" || cfg.CAFile != "" {
		pem, where := []byte(cfg.CAPEM), "the source's caPem"
		if cfg.CAPEM == "" {
			var err error
			if pem, err = os.ReadFile(cfg.CAFile); err != nil {
				return nil, help.Errorf("vbr-ca-file-unusable", cfg.CAFile, err)
			}
			where = cfg.CAFile
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, help.Errorf("vbr-ca-file-unusable", where, "it holds no certificate")
		}
		tc.RootCAs = pool
	}
	return &Client{
		cfg:          cfg,
		http:         &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: tc}},
		PollInterval: 3 * time.Second,
		PageSize:     200,
	}, nil
}

func (c *Client) endpoint(path string, q url.Values) string {
	u := strings.TrimRight(c.cfg.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

func (c *Client) token(ctx context.Context, form url.Values) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/api/oauth2/token", nil), strings.NewReader(form.Encode()))
	if err != nil {
		return failf("VBR login: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("x-api-version", apiVersion)
	resp, err := c.http.Do(req)
	if err != nil {
		return failf("VBR login: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return help.Errorf("vbr-login-failed", c.cfg.BaseURL, resp.StatusCode, c.apiMessage(body))
	}
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &t); err != nil || t.Access == "" {
		return failf("VBR login returned no token")
	}
	c.access, c.refresh = t.Access, t.Refresh
	return nil
}

func (c *Client) login(ctx context.Context) error {
	return c.token(ctx, url.Values{"grant_type": {"password"}, "username": {c.cfg.Username}, "password": {c.cfg.Password}})
}

// reauth gets a new token, by refresh token first and by password if that fails.
func (c *Client) reauth(ctx context.Context, stale string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access != stale { // another call already renewed it
		return nil
	}
	if c.refresh != "" {
		if err := c.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.refresh}}); err == nil {
			return nil
		}
	}
	return c.login(ctx)
}

// apiMessage is the text VBR gave for a refusal. A server may echo the request, so every form of the password
// is removed from the whole answer first, and only then is the text cut short, so a cut can never leave part of
// the password. Percent-encodings match in either case of hex digit.
func (c *Client) apiMessage(body []byte) string {
	s := strings.TrimSpace(string(body))
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &m) == nil && m.Message != "" {
		s = m.Message
	}
	if p := c.cfg.Password; p != "" {
		jp, _ := json.Marshal(p)
		forms := []string{p, url.QueryEscape(p), url.PathEscape(p), strings.Trim(string(jp), `"`)}
		for _, form := range forms {
			s = regexp.MustCompile("(?i)"+regexp.QuoteMeta(form)).ReplaceAllString(s, "***")
		}
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// do sends one API call and decodes the JSON answer into out (when not nil).
func (c *Client) do(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return failf("VBR %s %s: %w", method, path, err)
		}
	}
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		if c.access == "" {
			if err := c.login(ctx); err != nil {
				c.mu.Unlock()
				return &NotSentError{Err: err}
			}
		}
		access := c.access
		c.mu.Unlock()

		req, err := http.NewRequestWithContext(ctx, method, c.endpoint(path, q), bytes.NewReader(payload))
		if err != nil {
			return failf("VBR %s %s: %w", method, path, err)
		}
		req.Header.Set("x-api-version", apiVersion)
		req.Header.Set("Authorization", "Bearer "+access)
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return failf("VBR %s %s: %w", method, path, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			// VBR refused the request as unauthorised, so it did not act on it
			if err := c.reauth(ctx, access); err != nil {
				return &NotSentError{Err: err}
			}
			continue
		}
		if resp.StatusCode >= 300 {
			return &AnsweredError{Err: failf("VBR %s %s failed (HTTP %d): %s", method, path, resp.StatusCode, c.apiMessage(body))}
		}
		if out != nil && len(body) > 0 {
			if err := json.Unmarshal(body, out); err != nil {
				return failf("VBR %s %s: unreadable answer: %w", method, path, err)
			}
		}
		return nil
	}
}

type page[T any] struct {
	Data       []T `json:"data"`
	Pagination struct {
		Total int `json:"total"`
	} `json:"pagination"`
}

func listAll[T any](ctx context.Context, c *Client, path string, q url.Values) ([]T, error) {
	var all []T
	size := c.PageSize
	for skip := 0; ; {
		qq := url.Values{}
		for k, v := range q {
			qq[k] = v
		}
		qq.Set("limit", strconv.Itoa(size))
		qq.Set("skip", strconv.Itoa(skip))
		var p page[T]
		if err := c.do(ctx, http.MethodGet, path, qq, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Data...)
		skip += len(p.Data)
		if len(p.Data) == 0 || skip >= p.Pagination.Total {
			return all, nil
		}
	}
}
