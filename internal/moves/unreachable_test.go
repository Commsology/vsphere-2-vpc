package moves

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

// downSources is a reachability check that fails for the named sources and passes for every other.
func downSources(names ...string) func(context.Context, sources.Source) error {
	down := map[string]bool{}
	for _, n := range names {
		down[n] = true
	}
	return func(_ context.Context, s sources.Source) error {
		if down[s.Name] {
			return errors.New("this server cannot connect to " + s.Host())
		}
		return nil
	}
}

func wantUnreachable(t *testing.T, what string, err error, name string) {
	t.Helper()
	if help.CodeOf(err) != "source-unreachable" || !strings.Contains(err.Error(), name) {
		t.Fatalf("%s: %v (%s), want source-unreachable naming %s", what, err, help.CodeOf(err), name)
	}
}

func TestEveryListingOnASourceThatDoesNotAnswerNamesTheSource(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.Reach = downSources("paris-vc", "hv-b", "ocp-b", "paris-vbr")
	d.ListVMs = func(_ context.Context, cfg nfc.VCenterConfig, _ string) ([]vsphere.VM, error) {
		if cfg.URL == parisSDK {
			return nil, errors.New("dial tcp 10.0.0.9:443: connect: connection refused")
		}
		return nil, nil
	}
	ctx := context.Background()
	_, err := d.VMs(ctx, "paris-vc", "")
	wantUnreachable(t, "vSphere", err, "paris-vc")
	if _, err := d.VMs(ctx, "london-vc", ""); err != nil {
		t.Fatalf("the London listing failed with Paris down: %v", err)
	}
	_, err = d.HyperVVMs(ctx, "hv-b")
	wantUnreachable(t, "Hyper-V", err, "hv-b")
	_, err = d.OCPVVMs(ctx, "ocp-b", "apps")
	wantUnreachable(t, "OpenShift", err, "ocp-b")
	_, err = d.Backups(ctx, "paris-vbr")
	wantUnreachable(t, "Veeam backups", err, "paris-vbr")
	_, err = d.RestorePoints(ctx, "paris-vbr", "app01")
	wantUnreachable(t, "Veeam restore points", err, "paris-vbr")
}

func TestAFailureOnASourceThatAnswersKeepsItsOwnReason(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.Reach = downSources()
	d.NewHyperV = func(hyperv.Config) (HyperV, error) {
		return nil, help.Errorf("hyperv-request-failed", "hv-a.example", "access denied")
	}
	d.NewOCPV = func(ocpv.Config) (OCPV, error) { return nil, errors.New("no cluster in this test") }
	d.NewBackup = func(vbr.Config) (engine.Backup, error) { return nil, errors.New("no VBR in this test") }
	ctx := context.Background()
	if _, err := d.HyperVVMs(ctx, "hv-a"); help.CodeOf(err) != "hyperv-request-failed" {
		t.Fatalf("Hyper-V: %v", err)
	}
	if _, err := d.OCPVVMs(ctx, "ocp-a", "apps"); help.CodeOf(err) == "source-unreachable" {
		t.Fatalf("OpenShift: %v", err)
	}
	if _, err := d.Backups(ctx, ""); help.CodeOf(err) == "source-unreachable" {
		t.Fatalf("Veeam: %v", err)
	}
}

func TestASettingThatIsMissingIsNotCalledUnreachable(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.Reach = downSources("hv-b")
	d.NewHyperV = func(hyperv.Config) (HyperV, error) {
		return nil, help.Errorf("hyperv-settings-incomplete", "HYPERV_USERNAME")
	}
	if _, err := d.HyperVVMs(context.Background(), "hv-b"); help.CodeOf(err) == "source-unreachable" {
		t.Fatalf("a settings fault was reported as unreachable: %v", err)
	}
}

func TestAProposalOnASourceThatDoesNotAnswerNamesTheSource(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.Reach = downSources("paris-vc")
	d.NewSource = func(_ context.Context, cfg nfc.VCenterConfig) (VMSource, error) {
		if cfg.URL == parisSDK {
			return nil, errors.New("dial tcp 10.0.0.9:443: connect: connection refused")
		}
		return &namedVCenter{url: cfg.URL}, nil
	}
	req := proposeRequest()
	req.SourceName = "paris-vc"
	_, _, err := d.Propose(context.Background(), req)
	wantUnreachable(t, "proposal", err, "paris-vc")
	req.SourceName = ""
	if _, _, err := d.Propose(context.Background(), req); err != nil {
		t.Fatalf("the London proposal failed with Paris down: %v", err)
	}
}

func TestAnIBMCloudFailureInAProposalIsNotBlamedOnTheSource(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.Reach = downSources()
	d.NewVPC = func(string, string) (VPC, error) { return nil, errors.New("iam.cloud.ibm.com: connection refused") }
	_, _, err := d.Propose(context.Background(), proposeRequest())
	if err == nil || help.CodeOf(err) == "source-unreachable" {
		t.Fatalf("propose: %v", err)
	}
}

// A vCenter that takes the connection but never answers the login holds a proposal only for the login's limit, and the
// proposal then names the source.
func TestAProposalOnAVCenterThatNeverAnswersEndsAtTheLoginLimit(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.VCenterLoginTimeout = 20 * time.Millisecond
	d.NewSource = func(ctx context.Context, cfg nfc.VCenterConfig) (VMSource, error) {
		if cfg.URL == parisSDK {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &namedVCenter{url: cfg.URL}, nil
	}
	req := proposeRequest()
	req.SourceName = "paris-vc"
	done := make(chan error, 1)
	go func() { _, _, err := d.Propose(context.Background(), req); done <- err }()
	select {
	case err := <-done:
		wantUnreachable(t, "proposal", err, "paris-vc")
	case <-time.After(5 * time.Second):
		t.Fatal("the proposal waited for a vCenter that never answers")
	}
}

func TestAListingLoginThatNeverAnswersEndsAtTheLimit(t *testing.T) {
	hang := func(ctx context.Context, _ nfc.VCenterConfig) (vcSession, error) { <-ctx.Done(); return nil, ctx.Err() }
	done := make(chan error, 1)
	go func() {
		_, err := listVMsVia(context.Background(), nfc.VCenterConfig{}, "/", 20*time.Millisecond, hang)
		done <- err
	}()
	select {
	case err := <-done:
		if help.CodeOf(err) != "source-login-no-answer" {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the listing waited for a vCenter that never answers")
	}
}

func TestAListingThatGotNoAnswerNamesTheSourceWithoutACheck(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.ListVMs = func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error) {
		return nil, noAnswer(30 * time.Second)
	}
	_, err := d.VMs(context.Background(), "paris-vc", "")
	wantUnreachable(t, "vSphere", err, "paris-vc")
}

func TestACancelledListingIsNotCalledUnreachable(t *testing.T) {
	s := newSeveral(t)
	d := s.deps()
	d.Reach = downSources("paris-vc")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.ListVMs = func(ctx context.Context, _ nfc.VCenterConfig, _ string) ([]vsphere.VM, error) { return nil, ctx.Err() }
	if _, err := d.VMs(ctx, "paris-vc", ""); help.CodeOf(err) == "source-unreachable" {
		t.Fatalf("a listing the caller left was reported as unreachable: %v", err)
	}
}
