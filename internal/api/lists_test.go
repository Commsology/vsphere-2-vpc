package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// fakeLister is the VPC calls for one region. A non-nil err is what every call answers.
type fakeLister struct {
	err        error
	region     string
	vpcAsked   []string
	allSubnets []vpc.Subnet
	extraKeys  []vpc.Key
}

func (f *fakeLister) Zones(context.Context) ([]vpc.Zone, error) {
	return []vpc.Zone{{Name: f.region + "-1"}, {Name: f.region + "-3"}}, f.err
}
func (f *fakeLister) RegionSubnets(context.Context) ([]vpc.Subnet, error) {
	return f.allSubnets, f.err
}
func (f *fakeLister) Subnets(_ context.Context, name string) ([]vpc.Subnet, error) {
	f.vpcAsked = append(f.vpcAsked, name)
	return []vpc.Subnet{{ID: "sn-1", Name: "in-" + name, VPC: name}}, f.err
}
func (f *fakeLister) SecurityGroups(_ context.Context, name string) ([]vpc.SecurityGroup, error) {
	f.vpcAsked = append(f.vpcAsked, name)
	return []vpc.SecurityGroup{{ID: "sg-1", Name: "web"}}, f.err
}
func (f *fakeLister) Profiles(context.Context) ([]vpc.Profile, error) {
	return []vpc.Profile{{Name: "bx2-2x8", Family: "balanced"}}, f.err
}
func (f *fakeLister) Keys(context.Context) ([]vpc.Key, error) {
	return append([]vpc.Key{{ID: "k-1", Name: "ops", Type: "rsa"}}, f.extraKeys...), f.err
}
func (f *fakeLister) Images(context.Context) ([]vpc.Image, error) {
	return []vpc.Image{{ID: "i-1", Name: "ubuntu", OS: "Ubuntu Linux"}}, f.err
}

func (e *env) withLister(f *fakeLister) {
	e.deps.VPC = func(region string) (VPCLister, error) {
		f.region = region
		return f, nil
	}
	e.h = New(e.deps)
}

var vpcCalls = []string{"/vpc/zones", "/vpc/subnets", "/vpc/profiles", "/vpc/keys", "/vpc/images", "/vpc/security-groups"}

func TestVPCListsNeedARegion(t *testing.T) {
	e := newEnv(t, 0)
	e.withLister(&fakeLister{})
	for _, path := range vpcCalls {
		for _, q := range []string{"", "?region=", "?region=EU-DE", "?region=eu%20de", "?region=../x"} {
			if q == "" {
				q = "?vpc=v"
			} else {
				q += "&vpc=v"
			}
			rec := get(e.h, path+q)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s%s: %d %s", path, q, rec.Code, rec.Body)
				continue
			}
			wantErrorCode(t, decode[errorBody](t, rec), "region-invalid")
		}
	}
}

func TestVPCListsAnswerForTheRegion(t *testing.T) {
	e := newEnv(t, 0)
	f := &fakeLister{}
	e.withLister(f)
	for path, want := range map[string]string{
		"/vpc/zones?region=eu-de":                   `"eu-de-3"`,
		"/vpc/profiles?region=eu-de":                `"bx2-2x8"`,
		"/vpc/keys?region=eu-de":                    `"type":"rsa"`,
		"/vpc/images?region=eu-de":                  `"os":"Ubuntu Linux"`,
		"/vpc/security-groups?region=eu-de&vpc=lab": `"name":"web"`,
		"/vpc/subnets?region=eu-de&vpc=lab":         `"in-lab"`,
	} {
		rec := get(e.h, path)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if f.region != "eu-de" {
		t.Errorf("region %q", f.region)
	}
}

func TestSubnetsWithoutVPCListTheRegion(t *testing.T) {
	e := newEnv(t, 0)
	f := &fakeLister{allSubnets: []vpc.Subnet{{ID: "sn-1", Name: "a", VPC: "one", ResourceGroup: "rg"}, {ID: "sn-2", Name: "b", VPC: "two"}}}
	e.withLister(f)
	rec := get(e.h, "/vpc/subnets?region=eu-de")
	got := decode[[]vpc.Subnet](t, rec)
	if rec.Code != 200 || len(got) != 2 || got[0].VPC != "one" || got[0].ResourceGroup != "rg" || got[1].VPC != "two" || len(f.vpcAsked) != 0 {
		t.Fatalf("%d %+v asked %v", rec.Code, got, f.vpcAsked)
	}
	if body := get(e.h, "/vpc/subnets?region=eu-de&vpc=one").Body.String(); len(f.vpcAsked) != 1 || f.vpcAsked[0] != "one" {
		t.Fatalf("a vpc names the one to list: %v %s", f.vpcAsked, body)
	}
}

func TestEmptyVPCListsAreEmptyArrays(t *testing.T) {
	e := newEnv(t, 0)
	e.withLister(&fakeLister{})
	if body := strings.TrimSpace(get(e.h, "/vpc/subnets?region=eu-de").Body.String()); body != "[]" {
		t.Fatalf("%s", body)
	}
}

func TestSecurityGroupsNeedAVPC(t *testing.T) {
	e := newEnv(t, 0)
	e.withLister(&fakeLister{})
	rec := get(e.h, "/vpc/security-groups?region=eu-de")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decode[errorBody](t, rec), "vpc-name-missing")
}

func TestVPCListFailureIs502(t *testing.T) {
	e := newEnv(t, 0)
	e.withLister(&fakeLister{err: errors.New("IBM Cloud refused the call with key " + secretKey)})
	for _, path := range vpcCalls {
		rec := get(e.h, path+"?region=eu-de&vpc=lab")
		if rec.Code != http.StatusBadGateway {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
			continue
		}
		wantErrorCode(t, decode[errorBody](t, rec), "vpc-request-failed")
		if strings.Contains(rec.Body.String(), secretKey) {
			t.Errorf("%s answered with the API key: %s", path, rec.Body)
		}
	}
}

func TestRegionLookupFailureIs502(t *testing.T) {
	e := newEnv(t, 0)
	e.deps.VPC = func(string) (VPCLister, error) { return nil, errors.New("no key") }
	e.h = New(e.deps)
	rec := get(e.h, "/vpc/zones?region=eu-de")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decode[errorBody](t, rec), "region-lookup-failed")
}

func TestVMListFailsAsTheCallerShouldSee(t *testing.T) {
	e := newEnv(t, 0)
	var folder string
	list := func(_ context.Context, _ nfc.VCenterConfig, f string) ([]vsphere.VM, error) {
		folder = f
		return []vsphere.VM{{Moref: "vm-1", Name: "web01", PowerState: "poweredOn"}}, nil
	}
	e.deps.Moves.ListVMs = list
	e.h = New(e.deps)
	rec := get(e.h, "/vsphere/vms?folder=/DC0/vm/prod")
	got := decode[[]moves.VMView](t, rec)
	if rec.Code != 200 || len(got) != 1 || got[0].Name != "web01" || folder != "/DC0/vm/prod" {
		t.Fatalf("%d %s folder %q", rec.Code, rec.Body, folder)
	}
	if rec := get(e.h, "/vsphere/vms"); rec.Code != 200 || folder != "/" {
		t.Fatalf("no folder means the whole inventory: %d folder %q", rec.Code, folder)
	}

	e.deps.Moves.ListVMs = func(context.Context, nfc.VCenterConfig, string) ([]vsphere.VM, error) {
		return nil, errors.New("log in to https://admin:" + secretPW + "@vc.example/sdk failed")
	}
	e.h = New(e.deps)
	rec = get(e.h, "/vsphere/vms")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), secretPW) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decode[errorBody](t, rec), "vcenter-request-failed")

	e.deps.Moves.Getenv = func(string) string { return "" }
	e.h = New(e.deps)
	rec = get(e.h, "/vsphere/vms")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decode[errorBody](t, rec), "source-not-configured")
}

func TestVMListWithSomeVCenterSettingsMissingIs409(t *testing.T) {
	e := newEnv(t, 0)
	e.deps.Moves.Getenv = func(k string) string { return map[string]string{"GOVC_URL": "vc.example"}[k] }
	e.h = New(e.deps)
	rec := get(e.h, "/vsphere/vms")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "GOVC_USERNAME") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestListsNeedSignIn(t *testing.T) {
	e := newEnv(t, 0)
	e.withLister(&fakeLister{})
	paths := append([]string{"/vsphere/vms", "/hyperv/vms", "/settings"}, vpcCalls...)
	for _, path := range paths {
		url := path + "?region=eu-de&vpc=lab"
		if rec := call(e.h, "GET", url, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s with no header: %d", path, rec.Code)
		}
		if rec := call(e.h, "GET", url, "", "Bearer outsider"); rec.Code != http.StatusForbidden {
			t.Errorf("%s for an outsider: %d", path, rec.Code)
		}
	}
}

func TestKeysLeaveOutThePerMoveKeys(t *testing.T) {
	e := newEnv(t, 0)
	e.withLister(&fakeLister{extraKeys: []vpc.Key{
		{ID: "k-2", Name: "v2v-0a1b2c3d-key"},
		{ID: "k-3", Name: "v2v-ops-key"},
		{ID: "k-4", Name: "v2v-0a1b2c3d-key-backup"},
	}})
	got := decode[[]vpc.Key](t, get(e.h, "/vpc/keys?region=eu-de"))
	var names []string
	for _, k := range got {
		names = append(names, k.Name)
	}
	if strings.Join(names, ",") != "ops,v2v-ops-key,v2v-0a1b2c3d-key-backup" {
		t.Fatalf("%v", names)
	}
}

func TestVPCListsWithNoListerAre503(t *testing.T) {
	e := newEnv(t, 0)
	e.deps.VPC = nil
	e.h = New(e.deps)
	rec := get(e.h, "/vpc/zones?region=eu-de")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decode[errorBody](t, rec), "vpc-lister-missing")
}
