package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestCheckVCenterPassesWhenTheNameResolvesAndAnswers(t *testing.T) {
	var dialled string
	err := checkVCenter(context.Background(), "https://vc.example/sdk",
		func(context.Context, string) ([]string, error) { return []string{"10.1.1.1"}, nil },
		func(_ context.Context, _, addr string) (net.Conn, error) {
			dialled = addr
			c, _ := net.Pipe()
			return c, nil
		})
	if err != nil || dialled != "vc.example:443" {
		t.Fatalf("err %v dialled %q", err, dialled)
	}
}

func TestCheckVCenterUsesThePortInGOVCURL(t *testing.T) {
	var dialled string
	_ = checkVCenter(context.Background(), "vc.example:8443",
		func(context.Context, string) ([]string, error) { return []string{"10.1.1.1"}, nil },
		func(_ context.Context, _, addr string) (net.Conn, error) {
			dialled = addr
			c, _ := net.Pipe()
			return c, nil
		})
	if dialled != "vc.example:8443" {
		t.Fatalf("dialled %q", dialled)
	}
}

func TestCheckVCenterNamesTheHostAndTheFixWhenTheNameDoesNotResolve(t *testing.T) {
	err := checkVCenter(context.Background(), "https://vc.example",
		func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") },
		func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("dialled an unresolved name")
			return nil, nil
		})
	if help.CodeOf(err) != "vcenter-name-unresolvable" {
		t.Fatalf("code %q err %v", help.CodeOf(err), err)
	}
	for _, want := range []string{"vc.example", "/etc/hosts"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err.Error(), want)
		}
	}
}

func TestCheckVCenterReportsAnUnreachableHost(t *testing.T) {
	err := checkVCenter(context.Background(), "https://vc.example",
		func(context.Context, string) ([]string, error) { return []string{"10.1.1.1"}, nil },
		func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("i/o timeout") })
	if help.CodeOf(err) != "vcenter-unreachable" || !strings.Contains(err.Error(), "vc.example:443") {
		t.Fatalf("code %q err %v", help.CodeOf(err), err)
	}
}

func TestConfigKeepsTheVCenterAddressAndWhetherVBRIsSet(t *testing.T) {
	c, err := loadConfig(env(fullEnv()))
	if err != nil || c.VCenterURL != "vc.example" || c.VBRSet {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(env(vbrEnv(fullEnv())))
	if err != nil || !c.VBRSet {
		t.Fatalf("%+v %v", c, err)
	}
	e := vbrEnv(fullEnv())
	for _, n := range []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"} {
		delete(e, n)
	}
	c, err = loadConfig(env(e))
	if err != nil || c.VCenterURL != "" {
		t.Fatalf("a v2vd with no vCenter has no address to check: %+v %v", c, err)
	}
}

func TestServeStopsBeforeListeningWhenVCenterIsTheOnlySourceAndCannotBeReached(t *testing.T) {
	r := newRig(t, 0)
	r.cfg.VCenterURL = "vc.example"
	r.deps.CheckVCenter = func(context.Context, string) error {
		return help.Errorf("vcenter-name-unresolvable", "vc.example", "no such host")
	}
	err := serve(context.Background(), r.cfg, r.deps)
	if help.CodeOf(err) != "vcenter-name-unresolvable" {
		t.Fatalf("err %v", err)
	}
	select {
	case a := <-r.ready:
		t.Fatalf("listened on %s", a)
	default:
	}
}

func TestServeWarnsAndCarriesOnWhenVBRIsAlsoConfigured(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	r := newRig(t, 0)
	r.cfg.VCenterURL, r.cfg.VBRSet = "vc.example", true
	r.deps.CheckVCenter = func(context.Context, string) error {
		return help.Errorf("vcenter-unreachable", "vc.example:443", "i/o timeout")
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := r.start(ctx)
	r.addr(t, out)
	cancel()
	within(t, out, 5*time.Second)
	if !strings.Contains(buf.String(), "vc.example:443") || !strings.Contains(buf.String(), "vcenter-unreachable") {
		t.Fatalf("no warning in the log: %q", buf.String())
	}
}

// GOVC_URL can hold user:password@host; no error or log line may repeat it.
func TestGOVCURLWithAPasswordNeverAppearsInTheErrorOrTheLog(t *testing.T) {
	for _, raw := range []string{"https://admin:s3cret-pw@vc.example/sdk", "https://admin:s3cret-pw@vc.example:99999999/%zz", "admin:s3cret-pw@vc.example\x7f"} {
		for name, lookup := range map[string]func(context.Context, string) ([]string, error){
			"unresolved": func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") },
			"reachable":  func(context.Context, string) ([]string, error) { return []string{"10.1.1.1"}, nil },
		} {
			err := checkVCenter(context.Background(), raw, lookup,
				func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("i/o timeout") })
			if err == nil || strings.Contains(err.Error(), "s3cret-pw") {
				t.Errorf("%s %q: err %v", name, raw, err)
			}
		}
	}
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	cfg := config{VCenterURL: "https://admin:s3cret-pw@vc.example", VBRSet: true}
	d := serveDeps{CheckVCenter: func(ctx context.Context, u string) error {
		return checkVCenter(ctx, u, func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") }, nil)
	}}
	if err := checkVCenterAtStart(context.Background(), cfg, d); err != nil || buf.Len() == 0 || strings.Contains(buf.String(), "s3cret-pw") {
		t.Fatalf("err %v log %q", err, buf.String())
	}
}
