package hyperv

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/masterzen/winrm"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// maxCommandChars is what one WinRM command line may hold: cmd.exe stops at 8191 characters, and an encoded PowerShell
// script is longer than the script.
const maxCommandChars = 8000

// Runner runs one PowerShell script on the host and returns what it printed. A script that fails is an error.
type Runner interface {
	Run(ctx context.Context, script string) (string, error)
}

// Client talks to one Hyper-V host.
type Client struct {
	run  Runner
	host string
	// Secrets are removed from every error text. New sets the password and the Basic header made from it.
	Secrets []string
	// Poll is how often Stop looks at the VM's state; zero means two seconds.
	Poll time.Duration
	// DefaultStopWait is how long a graceful Stop waits when no turn-off time is given; zero means ten minutes.
	DefaultStopWait time.Duration
}

// NewClient is a client over any runner. password is removed from the errors it returns.
func NewClient(r Runner, password string) *Client {
	c := &Client{run: r}
	if password != "" {
		c.Secrets = []string{password}
	}
	return c
}

// New connects to the host in cfg. It does not contact the host. The certificate is checked unless cfg.InsecureTLS is
// set; with cfg.CertSHA256 it accepts only the certificate with that fingerprint.
func New(cfg Config) (*Client, error) {
	host, port, err := cfg.endpoint()
	if err != nil {
		return nil, err
	}
	if err := cfg.checkTLS(); err != nil {
		return nil, err
	}
	var pin *tls.Config
	if cfg.CertSHA256 != "" {
		if pin, err = pinnedTLS(cfg.CertSHA256, time.Now); err != nil {
			return nil, err
		}
	}
	ca, where := []byte(cfg.CAPEM), "the source's caPem"
	if cfg.CAPEM == "" && cfg.CAFile != "" {
		if ca, err = os.ReadFile(cfg.CAFile); err != nil {
			return nil, help.Errorf("hyperv-ca-file-unusable", cfg.CAFile, err)
		}
		where = cfg.CAFile
	}
	if len(ca) > 0 && !strings.Contains(string(ca), "BEGIN CERTIFICATE") {
		return nil, help.Errorf("hyperv-ca-file-unusable", where, "it holds no certificate")
	}
	if len(ca) == 0 {
		ca = nil
	}
	ep := winrm.NewEndpoint(host, port, true, cfg.InsecureTLS, ca, nil, nil, 60*time.Second)
	params := winrm.DefaultParameters
	if cfg.Kerberos() {
		if params, err = kerberosParameters(cfg, host, port); err != nil {
			return nil, err
		}
	}
	if pin != nil {
		params = withPin(params, pin)
	}
	wc, err := winrm.NewClientWithParameters(ep, cfg.Username, cfg.Password, params)
	if err != nil {
		return nil, help.Errorf("hyperv-ca-file-unusable", where, "it holds no usable certificate")
	}
	c := NewClient(&winrmRunner{c: wc}, cfg.Password)
	c.host = cfg.Host()
	c.Secrets = append(c.Secrets, base64.StdEncoding.EncodeToString([]byte(cfg.Username+":"+cfg.Password)))
	return c, nil
}

// withPin returns params with every transport it makes carrying the pin check; the default transport is the library's
// plain HTTP one.
func withPin(params *winrm.Parameters, pin *tls.Config) *winrm.Parameters {
	p := *params
	inner := p.TransportDecorator
	if inner == nil {
		inner = func() winrm.Transporter { return winrm.NewClientWithDial(p.Dial) }
	}
	p.TransportDecorator = func() winrm.Transporter { return pinnedTransport{Transporter: inner(), cfg: pin} }
	return &p
}

// scriptError is a failure of a script on the host. Client wraps it in hyperv-request-failed before anyone sees it.
type scriptError string

func (e scriptError) Error() string { return string(e) }

// winrmRunner runs a script as an encoded PowerShell command over WinRM.
type winrmRunner struct{ c *winrm.Client }

func (r *winrmRunner) Run(ctx context.Context, script string) (string, error) {
	cmd := encodeCommand(script)
	if len(cmd) > maxCommandChars {
		return "", scriptError("the script is too long for one WinRM command")
	}
	stdout, stderr, code, err := r.c.RunCmdWithContext(ctx, cmd)
	if err != nil {
		return "", err
	}
	if code != 0 {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(stdout)
		}
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return "", scriptError("PowerShell exit " + strconv.Itoa(code) + ": " + msg)
	}
	return stdout, nil
}

func encodeCommand(script string) string { return winrm.Powershell(script) }

// call runs a script and returns its output, with the secrets removed from any error.
func (c *Client) call(ctx context.Context, what, script string) (string, error) {
	out, err := c.run.Run(ctx, script)
	if err != nil {
		return "", help.Errorf("hyperv-request-failed", c.hostName(), c.redact(what+": "+shortFault(err.Error())))
	}
	return out, nil
}

func (c *Client) hostName() string {
	if c.host == "" {
		return "(the host)"
	}
	return c.host
}

func (c *Client) redact(s string) string {
	for _, secret := range c.Secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}

var (
	faultSubcode = regexp.MustCompile(`(?s)<(?:\w+:)?Subcode>\s*<(?:\w+:)?Value>\s*([^<]*?)\s*</`)
	faultCode    = regexp.MustCompile(`(?s)<(?:\w+:)?Code>\s*<(?:\w+:)?Value>\s*([^<]*?)\s*</`)
	faultText    = regexp.MustCompile(`(?s)<(?:\w+:)?Text[^>]*>\s*([^<]*?)\s*</`)
)

// shortFault cuts a WinRM response body out of an error. The library puts the whole SOAP envelope in the message of a
// refused request; the envelope names the host and carries identifiers and namespaces that help no one. What is kept
// is the text before the body (the HTTP status) and the fault code and text, or a note that the body was left out.
func shortFault(msg string) string {
	i := strings.Index(msg, "<")
	if i < 0 {
		return msg
	}
	head, body := strings.TrimSpace(msg[:i]), msg[i:]
	code := ""
	if m := faultSubcode.FindStringSubmatch(body); m != nil {
		code = m[1]
	} else if m := faultCode.FindStringSubmatch(body); m != nil {
		code = m[1]
	}
	text := ""
	if m := faultText.FindStringSubmatch(body); m != nil {
		text = m[1]
	}
	switch {
	case code != "" && text != "":
		return head + " fault " + code + ": " + text
	case code != "" || text != "":
		return head + " fault " + code + text
	default:
		return head + " (the response body is left out)"
	}
}
