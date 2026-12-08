package sources

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// twoVCentersAndTwoClusters is two vCenters, one marked default, and two OpenShift clusters with no default.
const twoVCentersAndTwoClusters = `sources:
  - name: london-vc
    kind: vcenter
    url: https://vc-london.example.com/sdk
    thumbprint: AB:CD
    default: true
  - name: paris-vc
    kind: vcenter
    url: https://vc-paris.example.com/sdk
    thumbprint: 12:34
  - name: ocp-a
    kind: ocpv
    url: https://api.a.example:6443
    insecureTls: true
  - name: ocp-b
    kind: ocpv
    url: https://api.b.example:6443
    insecureTls: true
`

func resolveSet(t *testing.T) *Set {
	t.Helper()
	s, err := Load(env(withFile(withLogins(map[string]string{}, "london-vc", "paris-vc", "ocp-a", "ocp-b"))),
		file("/etc/v2vd-sources.yaml", twoVCentersAndTwoClusters))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestResolveANamedSourceOfTheRightKind(t *testing.T) {
	src, err := resolveSet(t).Resolve(VCenter, "paris-vc", "")
	if err != nil || src.Name != "paris-vc" {
		t.Fatalf("got %s, %v", src.Name, err)
	}
}

func TestResolveANamedVSphereSourceChecksThePlansAddress(t *testing.T) {
	s := resolveSet(t)
	if src, err := s.Resolve(VCenter, "paris-vc", "https://VC-Paris.example.com:443/sdk"); err != nil || src.Name != "paris-vc" {
		t.Fatalf("same address: got %s, %v", src.Name, err)
	}
	_, err := s.Resolve(VCenter, "paris-vc", "https://vc-london.example.com/sdk")
	if help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
	if !strings.Contains(err.Error(), "paris-vc") || !strings.Contains(err.Error(), "https://vc-london.example.com") {
		t.Errorf("the refusal names neither the source nor the plan's address: %v", err)
	}
}

func TestResolveByTheVSpherePlansAddressGivesTwoVMsForOneMoref(t *testing.T) {
	// vm-12 in London and vm-12 in Paris are two VMs: the plan's vm.vcenter says which
	s := resolveSet(t)
	a, err := s.Resolve(VCenter, "", "https://vc-london.example.com/sdk")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Resolve(VCenter, "", "https://vc-paris.example.com/sdk")
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "london-vc" || b.Name != "paris-vc" {
		t.Fatalf("got %s and %s", a.Name, b.Name)
	}
}

func TestResolveByAnAddressSharedByTwoNamesTakesTheDefaultOfThem(t *testing.T) {
	body := `sources:
  - name: lab-a
    kind: vcenter
    url: https://vc.example/sdk
    thumbprint: AB
  - name: lab-b
    kind: vcenter
    url: https://vc.example/sdk
    thumbprint: AB
    default: true
`
	s, err := Load(env(withFile(withLogins(map[string]string{}, "lab-a", "lab-b"))), file("/etc/v2vd-sources.yaml", body))
	if err != nil {
		t.Fatal(err)
	}
	src, err := s.Resolve(VCenter, "", "https://vc.example/sdk")
	if err != nil || src.Name != "lab-b" {
		t.Fatalf("got %s, %v", src.Name, err)
	}
}

func TestResolveWithNoNameAndNoAddressIsTheDefaultOfTheKind(t *testing.T) {
	src, err := resolveSet(t).Resolve(VCenter, "", "")
	if err != nil || src.Name != "london-vc" {
		t.Fatalf("got %s, %v", src.Name, err)
	}
}

func TestResolveTheLegacySourceIsTheDefault(t *testing.T) {
	e := withFile(withLogins(legacyVCenter(), "paris-vc"))
	s, err := Load(env(e), file("/etc/v2vd-sources.yaml", `sources:
  - name: paris-vc
    kind: vcenter
    url: https://vc-paris.example.com/sdk
    thumbprint: 12:34
`))
	if err != nil {
		t.Fatal(err)
	}
	src, err := s.Resolve(VCenter, "", "")
	if err != nil || src.Name != "vcenter" || !src.Legacy {
		t.Fatalf("got %+v, %v", src, err)
	}
}

func TestResolveWithSeveralAndNoDefaultIsSourceNameRequiredListingTheNames(t *testing.T) {
	_, err := resolveSet(t).Resolve(OCPV, "", "")
	if help.CodeOf(err) != "source-name-required" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
	if !strings.Contains(err.Error(), "ocp-a, ocp-b") {
		t.Errorf("the names are not listed: %v", err)
	}
}

func TestResolveAnUnknownNameIsSourceUnknown(t *testing.T) {
	_, err := resolveSet(t).Resolve(VCenter, "rome-vc", "")
	if help.CodeOf(err) != "source-unknown" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
	if !strings.Contains(err.Error(), "london-vc, paris-vc") {
		t.Errorf("the names of the kind are not listed: %v", err)
	}
}

func TestResolveANameOfAnotherKindIsSourceKindMismatch(t *testing.T) {
	_, err := resolveSet(t).Resolve(VCenter, "ocp-a", "")
	if help.CodeOf(err) != "source-kind-mismatch" {
		t.Fatalf("code = %q (%v)", help.CodeOf(err), err)
	}
}

func TestResolveAVSphereAddressThatNoSourceHas(t *testing.T) {
	// one vCenter: the plan's address is checked too, so a moref is never run against another vCenter
	s, err := Load(env(legacyVCenter()), noFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(VCenter, "", "https://vc1/sdk"); help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("one vCenter: code = %q (%v)", help.CodeOf(err), err)
	}
	// several: the plan's VM is in none of them, so it is refused rather than looked for in the default
	_, err = resolveSet(t).Resolve(VCenter, "", "https://vc-rome.example.com/sdk")
	if help.CodeOf(err) != "source-address-mismatch" {
		t.Fatalf("several: code = %q (%v)", help.CodeOf(err), err)
	}
}

// GOVC_URL may be a host name or a full address, and a plan holds the SDK address made of it: every form names one
// vCenter, so an existing install's plans and records still resolve.
func TestResolveTreatsEveryFormOfTheVCentersAddressAsOne(t *testing.T) {
	for _, govc := range []string{"vc.example", "https://vc.example", "https://vc.example/sdk", "VC.example:443"} {
		e := legacyVCenter()
		e["GOVC_URL"] = govc
		s, err := Load(env(e), noFile)
		if err != nil {
			t.Fatal(err)
		}
		for _, addr := range []string{"vc.example", "https://vc.example", "https://vc.example/sdk", "https://VC.EXAMPLE:443/sdk/"} {
			if src, err := s.Resolve(VCenter, "", addr); err != nil || src.Name != "vcenter" {
				t.Errorf("GOVC_URL %q, plan %q: got %s, %v", govc, addr, src.Name, err)
			}
		}
	}
}

func TestResolveRefusesARemovingSourceForNewWork(t *testing.T) {
	s := resolveSet(t)
	for i := range s.list {
		if s.list[i].Name == "paris-vc" {
			s.list[i].State = Removing
		}
	}
	for _, c := range []struct{ name, addr string }{{"paris-vc", ""}, {"", "https://vc-paris.example.com/sdk"}} {
		_, err := s.Resolve(VCenter, c.name, c.addr)
		if help.CodeOf(err) != "source-removing" {
			t.Errorf("%+v: code = %q (%v)", c, help.CodeOf(err), err)
		}
	}
}

func TestResolveRecordUsesTheNameAndChecksTheAddress(t *testing.T) {
	s := resolveSet(t)
	src, err := s.ResolveRecord("paris-vc", VCenter, "https://vc-paris.example.com")
	if err != nil || src.Name != "paris-vc" {
		t.Fatalf("got %s, %v", src.Name, err)
	}
	if _, err := s.ResolveRecord("rome-vc", VCenter, "https://vc-rome.example.com"); help.CodeOf(err) != "source-removed" {
		t.Errorf("gone: code = %q (%v)", help.CodeOf(err), err)
	}
	if _, err := s.ResolveRecord("paris-vc", VCenter, "https://vc-london.example.com"); help.CodeOf(err) != "source-address-mismatch" {
		t.Errorf("moved: code = %q (%v)", help.CodeOf(err), err)
	}
	if _, err := s.ResolveRecord("ocp-a", VCenter, "https://api.a.example:6443"); help.CodeOf(err) != "source-kind-mismatch" {
		t.Errorf("kind: code = %q (%v)", help.CodeOf(err), err)
	}
}

func TestResolveRecordAcceptsARemovingSource(t *testing.T) {
	s := resolveSet(t)
	for i := range s.list {
		if s.list[i].Name == "paris-vc" {
			s.list[i].State = Removing
		}
	}
	if _, err := s.ResolveRecord("paris-vc", VCenter, "https://vc-paris.example.com"); err != nil {
		t.Fatal(err)
	}
}
