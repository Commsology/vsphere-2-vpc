package guestrecv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// Client talks to a receiver's control socket.
type Client struct {
	hc *http.Client
}

// NewClient returns a client for the receiver whose folder is dir.
func NewClient(dir string) *Client {
	sock := filepath.Join(dir, socketName)
	return &Client{hc: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
		}}}}
}

func (c *Client) do(ctx context.Context, method, path string, in any, out any) error {
	var body io.Reader
	if in != nil {
		j, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://receiver"+path, body)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return errors.New(strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Info reads the receiver's fingerprint and address.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var in Info
	return in, c.do(ctx, http.MethodGet, "/info", nil, &in)
}

// WaitUp waits until the receiver answers, and returns its Info.
func (c *Client) WaitUp(ctx context.Context, wait time.Duration) (Info, error) {
	deadline := time.Now().Add(wait)
	for {
		in, err := c.Info(ctx)
		if err == nil {
			return in, nil
		}
		if time.Now().After(deadline) {
			return Info{}, fmt.Errorf("the receiver did not start: %w", err)
		}
		select {
		case <-ctx.Done():
			return Info{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Allow admits the agent whose certificate has this fingerprint, and no other.
func (c *Client) Allow(ctx context.Context, fingerprint string) error {
	return c.do(ctx, http.MethodPost, "/allow", map[string]string{"fingerprint": fingerprint}, nil)
}

// Wait waits until an agent has opened its control stream.
func (c *Client) Wait(ctx context.Context, wait time.Duration) error {
	return c.do(ctx, http.MethodGet, "/wait?ms="+strconv.Itoa(int(wait/time.Millisecond)), nil, nil)
}

// Start gives the agent a command.
func (c *Client) Start(ctx context.Context, cmd guestlink.Command) error {
	return c.do(ctx, http.MethodPost, "/start", cmd, nil)
}

// Status is the state of the agent's command.
func (c *Client) Status(ctx context.Context) (guestlink.Status, error) {
	var s statusJSON
	if err := c.do(ctx, http.MethodGet, "/status", nil, &s); err != nil {
		return guestlink.Status{}, err
	}
	return guestlink.Status{Running: s.Running, Error: s.Error, Report: s.Report}, nil
}

// Stop flushes and closes everything, and ends the receiver.
func (c *Client) Stop(ctx context.Context) error {
	_, err := c.StopCleared(ctx)
	return err
}

// StopCleared is Stop, and says how many bytes the receiver zeroed after each disk.
func (c *Client) StopCleared(ctx context.Context) ([]uint64, error) {
	var r StopResult
	err := c.do(ctx, http.MethodPost, "/stop", nil, &r)
	return r.Cleared, err
}

// Ctl is the command `v2v-reader ctl <verb>`: it reads the verb's JSON argument from in, runs the verb against the receiver in
// dir and writes the answer as JSON to out. The control side runs it over SSH.
func Ctl(ctx context.Context, dir, verb string, in io.Reader, out io.Writer) error {
	c := NewClient(dir)
	arg, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil {
		return err
	}
	var v any
	switch verb {
	case "info":
		v, err = c.Info(ctx)
	case "allow":
		var a struct {
			Fingerprint string `json:"fingerprint"`
		}
		if err = json.Unmarshal(arg, &a); err == nil {
			err = c.Allow(ctx, a.Fingerprint)
		}
	case "wait":
		var a struct {
			Ms int `json:"ms"`
		}
		if err = json.Unmarshal(arg, &a); err == nil {
			err = c.Wait(ctx, time.Duration(a.Ms)*time.Millisecond)
		}
	case "start":
		var cmd guestlink.Command
		if err = json.Unmarshal(arg, &cmd); err == nil {
			err = c.Start(ctx, cmd)
		}
	case "status":
		var st guestlink.Status
		if st, err = c.Status(ctx); err == nil {
			v = statusJSON{Running: st.Running, Error: st.Error, Report: st.Report}
		}
	case "stop":
		var cleared []uint64
		if cleared, err = c.StopCleared(ctx); err == nil {
			v = StopResult{Cleared: cleared}
		}
	default:
		return fmt.Errorf("ctl does not know %q", verb)
	}
	if err != nil {
		return err
	}
	if v == nil {
		v = struct{}{}
	}
	return json.NewEncoder(out).Encode(v)
}

// Status as JSON, for the control side that parses the output of `ctl status`.
type StatusJSON = statusJSON
