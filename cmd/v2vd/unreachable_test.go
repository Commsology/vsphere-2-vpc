package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// v2vd gives its listings and proposals the same reachability check as the sources list, so a source that does not
// answer is named in the answer.
func TestServeNamesTheSourceThatDoesNotAnswerInAListing(t *testing.T) {
	e := fullEnv()
	e["V2V_SOURCES_FILE"] = sourcesFile(t, twoMoreVCenters)
	addLogins(e, "london-vc", "paris-vc")
	c, err := loadConfig(env(e))
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, 0)
	r.cfg.Sources = c.Sources
	r.deps.CheckVCenter = func(context.Context, string) error { return nil }
	paris, _ := c.Sources.Get("paris-vc")
	r.deps.CheckSource = func(_ context.Context, s sources.Source) error {
		if s.Name == "paris-vc" {
			return errors.New("paris does not answer")
		}
		return nil
	}
	r.deps.Moves.ListVMs = func(_ context.Context, cfg nfc.VCenterConfig, _ string) ([]vsphere.VM, error) {
		if sources.NormalizeAddress(cfg.URL) == paris.Address {
			return nil, errors.New("connection refused")
		}
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := r.start(ctx)
	addr := r.addr(t, out)
	cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	req, _ := http.NewRequest("GET", "https://"+addr+"/api/v1/vsphere/vms?source=paris-vc", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	cancel()
	within(t, out, 5*time.Second)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "source-unreachable") || !strings.Contains(string(body), "paris-vc") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
