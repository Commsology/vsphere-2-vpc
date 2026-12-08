// Copied from veeam-vpc-restore@14e0e58 internal/client/client.go; changed: the import paths; moves for restores (start, list, get with its view, switchover, cancel, resume, release, log, watch); plans saved by v2vd; the V2V_ and IC_API_KEY names and v2vd in the texts; the VBR listings (Backups, RestorePoints) only: no VBR server list, VPC calls, serial console or export.

// Package client is the Go client of the v2vd REST API. v2v uses it; it holds no logic of its own.
package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/api"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/mapping"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/runner"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

// Config sets up a Client.
type Config struct {
	// BaseURL is v2vd's address, for example https://10.0.0.5:8443.
	BaseURL string
	// Token is an IBM Cloud IAM access token.
	Token string
	// TokenFromEnv is true when the user supplied Token themselves (V2V_TOKEN), so a refused token can be named as the cause.
	TokenFromEnv bool
	// HTTP is the HTTP client; it sets the TLS trust. A default is used when nil.
	HTTP *http.Client
}

// Client calls the API.
type Client struct{ cfg Config }

// New returns a Client.
func New(cfg Config) *Client {
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{}
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Client{cfg: cfg}
}

// APIError is an error the API answered with: plain words and a suggested next step.
type APIError struct {
	Status  int
	Message string
	Next    string
	// Code is the code of the message and Help the path of its entry in the errors reference, on v2vd's own address.
	Code string
	Help string
	// Refusals lists every reason when v2vd refused a plan; Message joins them.
	Refusals []help.Message
}

func (e *APIError) Error() string { return e.Message }

// HelpCode is the code of the message, so help.CodeOf finds it.
func (e *APIError) HelpCode() string { return e.Code }

// TokenFromEnv says whether the token is one the user supplied in V2V_TOKEN.
func (c *Client) TokenFromEnv() bool { return c.cfg.TokenFromEnv }

// BaseURL is v2vd's address without a trailing slash.
func (c *Client) BaseURL() string { return c.cfg.BaseURL }

const callTimeout = 60 * time.Second

func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.BaseURL+api.Prefix+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return nil, c.transportError(err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		derr := decodeError(resp)
		if ae, ok := derr.(*APIError); ok && ae.Status == http.StatusUnauthorized && c.cfg.TokenFromEnv {
			ae.Next = expiredTokenNext + joinNext(ae.Next)
		}
		return nil, derr
	}
	return resp, nil
}

const expiredTokenNext = "V2V_TOKEN is set and is the likely cause: it has probably expired. Get a new one with \"ibmcloud iam oauth-tokens\", or unset V2V_TOKEN to use IC_API_KEY"

func joinNext(next string) string {
	if next == "" {
		return ""
	}
	return "; v2vd suggests: " + next
}

// transportError says why a call could not be made: a certificate the pin or the trust settings refuse is reported
// as that, and anything else as v2vd that could not be reached.
func (c *Client) transportError(err error) error {
	var coded *help.Err
	if errors.As(err, &coded) && (coded.HelpCode() == "tls-fingerprint-mismatch" || coded.HelpCode() == "tls-no-certificate") {
		return coded
	}
	var (
		unknownCA x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
		verify    *tls.CertificateVerificationError
	)
	if errors.As(err, &unknownCA) || errors.As(err, &hostname) || errors.As(err, &invalid) || errors.As(err, &verify) {
		return help.Errorf("tls-certificate-untrusted", c.cfg.BaseURL, err)
	}
	return help.Errorf("v2vd-unreachable", c.cfg.BaseURL, err)
}

func decodeError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct {
		Error, Next, Code, Help string
		Refusals                []help.Message
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return &APIError{Status: resp.StatusCode, Message: e.Error, Next: e.Next, Code: e.Code, Help: e.Help, Refusals: e.Refusals}
	}
	return &APIError{Status: resp.StatusCode, Message: help.Text("v2vd-http-error", resp.StatusCode),
		Next: "check that V2V_URL is the address of v2vd and that nothing between you and it is changing the answer",
		Code: "v2vd-http-error", Help: help.Link("v2vd-http-error")}
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	resp, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return help.Errorf("v2vd-answer-unreadable", err)
	}
	return nil
}

// ServerVersion is the version v2vd reports at /healthz, which needs no login.
func (c *Client) ServerVersion(ctx context.Context) (string, error) {
	var out struct{ Version string }
	if err := c.do(ctx, http.MethodGet, "/healthz", nil, &out); err != nil {
		return "", err
	}
	return out.Version, nil
}

// ProposePlan asks v2vd for a plan, which v2vd saves and returns with its warnings.
func (c *Client) ProposePlan(ctx context.Context, req moves.ProposeRequest) (out store.SavedPlan, err error) {
	return out, c.do(ctx, http.MethodPost, "/plans", req, &out)
}

// Backups lists the machines VBR holds restore points of.
// sourceName names it; empty means the default VBR server.
func (c *Client) Backups(ctx context.Context, sourceName string) (out []vbr.VM, err error) {
	return out, c.do(ctx, http.MethodGet, "/vbr/vms"+sourceQuery(sourceName), nil, &out)
}

// sourceQuery is the ?source= of a call that reads a source, or nothing for the default.
func sourceQuery(sourceName string) string {
	if sourceName == "" {
		return ""
	}
	return "?" + url.Values{"source": {sourceName}}.Encode()
}

// Hooks lists the hooks installed on v2vd's control machine, by name.
func (c *Client) Hooks(ctx context.Context) (out []string, err error) {
	return out, c.do(ctx, http.MethodGet, "/hooks", nil, &out)
}

// Sources lists the sources v2vd moves from, with the last check of each.
func (c *Client) Sources(ctx context.Context) (out []api.SourceView, err error) {
	return out, c.do(ctx, http.MethodGet, "/sources", nil, &out)
}

// Mappings lists the saved mappings, sorted by name.
func (c *Client) Mappings(ctx context.Context) (out []mapping.Mapping, err error) {
	return out, c.do(ctx, http.MethodGet, "/mappings", nil, &out)
}

func mappingPath(name string) string { return "/mappings/" + url.PathEscape(name) }

// Mapping reads one saved mapping.
func (c *Client) Mapping(ctx context.Context, name string) (out mapping.Mapping, err error) {
	return out, c.do(ctx, http.MethodGet, mappingPath(name), nil, &out)
}

// SaveMapping saves a mapping under its own name, replacing any mapping of that name.
func (c *Client) SaveMapping(ctx context.Context, m mapping.Mapping) (out mapping.Mapping, err error) {
	return out, c.do(ctx, http.MethodPut, mappingPath(m.Name), m, &out)
}

// DeleteMapping deletes a saved mapping.
func (c *Client) DeleteMapping(ctx context.Context, name string) error {
	var out struct{ Deleted string }
	return c.do(ctx, http.MethodDelete, mappingPath(name), nil, &out)
}

// RestorePoints lists the restore points of one machine, newest first, each with whether VBR holds a finished scan of it.
func (c *Client) RestorePoints(ctx context.Context, sourceName, machine string) (out []moves.RestorePointView, err error) {
	return out, c.do(ctx, http.MethodGet, "/vbr/vms/"+url.PathEscape(machine)+"/restore-points"+sourceQuery(sourceName), nil, &out)
}

// StartMove starts a move and returns its record.
func (c *Client) StartMove(ctx context.Context, req api.StartRequest) (out store.Record, err error) {
	return out, c.do(ctx, http.MethodPost, "/moves", req, &out)
}

// Moves lists the moves.
func (c *Client) Moves(ctx context.Context) (out []store.Record, err error) {
	return c.MovesFrom(ctx, "")
}

// MovesFrom is Moves limited to the moves from the named source; an empty name asks for every move.
func (c *Client) MovesFrom(ctx context.Context, source string) (out []store.Record, err error) {
	path := "/moves"
	if source != "" {
		path += "?" + url.Values{"source": {source}}.Encode()
	}
	return out, c.do(ctx, http.MethodGet, path, nil, &out)
}

func movePath(id string) string { return "/moves/" + url.PathEscape(id) }

// Move gets one move: its record, whether v2vd runs it, and the predicted and measured stop.
func (c *Client) Move(ctx context.Context, id string) (out api.MoveView, err error) {
	return out, c.do(ctx, http.MethodGet, movePath(id), nil, &out)
}

func (c *Client) act(ctx context.Context, id, action string) (out store.Record, err error) {
	return out, c.do(ctx, http.MethodPost, movePath(id)+"/"+action, nil, &out)
}

// Switchover asks a running warm move to stop the VM and finish.
func (c *Client) Switchover(ctx context.Context, id string) (store.Record, error) {
	return c.act(ctx, id, "switchover")
}

// Cancel asks for a move to be cancelled.
func (c *Client) Cancel(ctx context.Context, id string) (store.Record, error) {
	return c.act(ctx, id, "cancel")
}

// Resume asks v2vd to continue a move whose process stopped.
func (c *Client) Resume(ctx context.Context, id string) (store.Record, error) {
	return c.act(ctx, id, "resume")
}

// Release deletes what a move kept for diagnosis (see engine Release).
func (c *Client) Release(ctx context.Context, id string) (store.Record, error) {
	return c.act(ctx, id, "release")
}

// Keep asks v2vd to keep a failed bare metal server, which it stopped and will delete, for hours more from now.
func (c *Client) Keep(ctx context.Context, id string, hours int) (out store.Record, err error) {
	return out, c.do(ctx, http.MethodPost, movePath(id)+"/keep", map[string]int{"hours": hours}, &out)
}

// ClosePublish tells v2vd that the VBR publish of a Veeam move was withdrawn by hand, and has it finish the tidy-up.
func (c *Client) ClosePublish(ctx context.Context, id string) (store.Record, error) {
	return c.act(ctx, id, "publish-withdrawn")
}

// Log returns the log of a move.
func (c *Client) Log(ctx context.Context, id string) (string, error) {
	return c.text(ctx, movePath(id)+"/log")
}

// exportTimeout is longer than callTimeout because the archive holds every log of every move chosen.
const exportTimeout = 10 * time.Minute

// ExportMoves copies the archive of the moves with the given ids, or of every move when there are none, to dst. It
// returns how many moves the archive holds and its size.
func (c *Client) ExportMoves(ctx context.Context, ids []string, dst io.Writer) (moves int, size int64, err error) {
	return c.ExportMovesFrom(ctx, ids, "", dst)
}

// ExportMovesFrom is ExportMoves limited to the moves from the named source; an empty name does not limit.
func (c *Client) ExportMovesFrom(ctx context.Context, ids []string, source string, dst io.Writer) (moves int, size int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	path := "/moves/export"
	if len(ids) > 0 || source != "" {
		q := url.Values{}
		if len(ids) > 0 {
			q["id"] = ids
		}
		if source != "" {
			q.Set("source", source)
		}
		path += "?" + q.Encode()
	}
	resp, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	size, err = io.Copy(dst, resp.Body)
	if err != nil {
		return 0, size, help.Errorf("v2vd-answer-unreadable", err)
	}
	moves, _ = strconv.Atoi(resp.Header.Get(api.ExportCountHeader))
	return moves, size, nil
}

// AgentDownload describes a per-move agent file that AgentFile copied.
type AgentDownload struct {
	// Name is the file name v2vd offers it under.
	Name string
	// Install is the one command that installs it.
	Install string
	Size    int64
}

// AgentFile copies the per-move agent file of a move to dst, for installing the agent by hand. The file holds the move's
// key: the caller keeps it owner-only.
func (c *Client) AgentFile(ctx context.Context, id string, dst io.Writer) (AgentDownload, error) {
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, "/moves/"+url.PathEscape(id)+"/agent", nil)
	if err != nil {
		return AgentDownload{}, err
	}
	defer resp.Body.Close()
	var d AgentDownload
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		d.Name = params["filename"]
	}
	d.Install = resp.Header.Get(api.InstallCommandHeader)
	if d.Size, err = io.Copy(dst, resp.Body); err != nil {
		return d, help.Errorf("v2vd-answer-unreadable", err)
	}
	return d, nil
}

func (c *Client) text(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// Watch follows a move on the event stream, calls onLog for each log line, and returns the final
// record. If the stream ends before the move does, it returns the record as it is then.
func (c *Client) Watch(ctx context.Context, id string, onLog func(string)) (store.Record, error) {
	resp, err := c.request(ctx, http.MethodGet, movePath(id)+"/events", nil)
	if err != nil {
		return store.Record{}, err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	var name, data string
	var last store.Record
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "":
			switch name {
			case "log":
				var text string
				if json.Unmarshal([]byte(data), &text) == nil {
					onLog(text)
				}
			case "record":
				_ = json.Unmarshal([]byte(data), &last)
			case "end":
				var rec store.Record
				if err := json.Unmarshal([]byte(data), &rec); err != nil {
					return store.Record{}, help.Errorf("v2vd-final-event-unreadable", err)
				}
				return rec, nil
			}
			name, data = "", ""
		}
	}
	if err := ctx.Err(); err != nil {
		return last, err
	}
	view, err := c.Move(ctx, id)
	if err != nil {
		return last, err
	}
	if view.Record.Outcome.Status == store.StatusRunning {
		return view.Record, help.Errorf("v2vd-connection-ended", id)
	}
	return view.Record, nil
}

// CheckBatch asks v2vd to check a batch. Nothing starts. A refusal comes back as an *APIError with every reason.
func (c *Client) CheckBatch(ctx context.Context, req api.BatchRequest) (out api.BatchCheck, err error) {
	return out, c.do(ctx, http.MethodPost, "/batches/check", req, &out)
}

// StartBatch asks v2vd to check a batch and start it, and returns the batch's id.
func (c *Client) StartBatch(ctx context.Context, req api.BatchRequest) (string, error) {
	var out api.BatchStarted
	err := c.do(ctx, http.MethodPost, "/batches", req, &out)
	return out.ID, err
}

// Batches lists the batches, newest first.
func (c *Client) Batches(ctx context.Context) (out []runner.View, err error) {
	return out, c.do(ctx, http.MethodGet, "/batches", nil, &out)
}

func batchPath(id string) string { return "/batches/" + url.PathEscape(id) }

// Batch gets one batch with each entry's move and status.
func (c *Client) Batch(ctx context.Context, id string) (out runner.View, err error) {
	return out, c.do(ctx, http.MethodGet, batchPath(id), nil, &out)
}

// SwitchoverBatch asks for the batch's warm moves to switch over, wave by wave.
func (c *Client) SwitchoverBatch(ctx context.Context, id string) (out runner.View, err error) {
	return out, c.do(ctx, http.MethodPost, batchPath(id)+"/switchover", nil, &out)
}

// CancelBatch cancels the batch's running moves and starts no more.
func (c *Client) CancelBatch(ctx context.Context, id string) (out runner.View, err error) {
	return out, c.do(ctx, http.MethodPost, batchPath(id)+"/cancel", nil, &out)
}
