package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

type fakeDriverFetcher struct {
	got   []worker.DriverPackage
	err   error
	calls int
	pkgs  []string
	mode  string
	src   worker.PackageSources
	devs  []string
}

func (f *fakeDriverFetcher) FetchDriverPackages(ctx context.Context, devs []string, root string, facts worker.BareMetalFacts, pkgs []string, mode string, src worker.PackageSources) ([]worker.DriverPackage, error) {
	f.calls++
	f.devs, f.pkgs, f.mode, f.src = devs, pkgs, mode, src
	return f.got, f.err
}

var extraPkg = []worker.DriverPackage{{Name: "linux-modules-extra-6.8.0-139-generic", Version: "6.8.0-139.149", File: "linux-modules-extra-6.8.0-139-generic_6.8.0-139.149_amd64.deb"}}

func noIonic() worker.BareMetalFacts {
	f := goodFacts()
	f.HasIonic = false
	f.PackageAvailable = map[string]bool{"linux-modules-extra-6.8.0-139-generic": true, "linux-image-amd64@backports": true}
	return f
}

func TestDriverFetchGetsNothingForAKernelWithIonic(t *testing.T) {
	c := &fakeDriverFetcher{got: extraPkg}
	d, err := fetchBareMetalDriver(context.Background(), c, bmGuestPlan("ubuntu", "24.04", ""), []string{"sdb"}, "", goodFacts(), nil)
	if err != nil || d != nil || c.calls != 0 {
		t.Errorf("%+v %v, %d calls", d, err, c.calls)
	}
}

func TestDriverFetchTakesTheModeTheGuestNeedsAsThePlanAllows(t *testing.T) {
	for _, c := range []struct {
		system, version, planMode, wantMode, wantPkg string
	}{
		{"ubuntu", "24.04", "", worker.DriverSameKernel, "linux-modules-extra-{kernel}"},
		// a plan that allows a newer kernel does not get one when the same-kernel package does
		{"ubuntu", "22.04", "newer-kernel", worker.DriverSameKernel, "linux-modules-extra-{kernel}"},
		{"debian", "12", "newer-kernel", worker.DriverNewerKernel, "linux-image-amd64@backports"},
	} {
		f := &fakeDriverFetcher{got: extraPkg}
		d, err := fetchBareMetalDriver(context.Background(), f, bmGuestPlan(c.system, c.version, c.planMode), []string{"sdb", "sdc"}, "", noIonic(), []string{"mirror.corp.example"})
		if err != nil {
			t.Fatalf("%s: %v", c.system, err)
		}
		want := &worker.DriverInstall{Mode: c.wantMode, Kernel: "6.8.0-139-generic", Packages: extraPkg}
		if !reflect.DeepEqual(d, want) || f.mode != c.wantMode || len(f.pkgs) != 1 || f.pkgs[0] != c.wantPkg {
			t.Errorf("%s %s: %+v, fetched %v as %s", c.system, c.planMode, d, f.pkgs, f.mode)
		}
		if f.src.System != c.system || len(f.src.Mirrors) != 1 || len(f.devs) != 2 {
			t.Errorf("%s: src %+v devs %v", c.system, f.src, f.devs)
		}
	}
}

// Acceptance 8: a guest that needs a newer kernel is refused unless the plan allows it, and nothing is fetched.
func TestDriverFetchRefusesANewerKernelUnlessAllowed(t *testing.T) {
	for _, mode := range []string{"", "same-kernel", "refuse"} {
		f := &fakeDriverFetcher{got: extraPkg}
		_, err := fetchBareMetalDriver(context.Background(), f, bmGuestPlan("debian", "12", mode), []string{"sdb"}, "", noIonic(), nil)
		if c := help.CodeOf(err); c != "bm-nic-driver-needs-newer-kernel" && !(mode == "refuse" && c == "bm-nic-driver-missing") {
			t.Errorf("%q: code %q (%v)", mode, c, err)
		}
		if f.calls != 0 {
			t.Errorf("%q: fetched", mode)
		}
	}
}

func TestDriverFetchFailureCarriesItsCode(t *testing.T) {
	f := &fakeDriverFetcher{err: errors.New("the driver packages were not fetched: apt could not read the package lists")}
	_, err := fetchBareMetalDriver(context.Background(), f, bmGuestPlan("ubuntu", "24.04", ""), []string{"sdb"}, "", noIonic(), nil)
	if help.CodeOf(err) != "bm-driver-fetch-failed" {
		t.Errorf("code %q (%v)", help.CodeOf(err), err)
	}
}

func TestTheRecordListsEveryPackageAndGivesTheInstallBack(t *testing.T) {
	d := &worker.DriverInstall{Mode: worker.DriverNewerKernel, Kernel: "6.1.0-56-cloud-amd64", Packages: []worker.DriverPackage{
		{Name: "linux-image-6.12.95+bpo-amd64", Version: "6.12.95-1~bpo12+1", File: "linux-image-6.12.95+bpo-amd64_6.12.95-1~bpo12+1_amd64.deb"},
		{Name: "linux-image-amd64", Version: "6.12.95-1~bpo12+1", File: "linux-image-amd64_6.12.95-1~bpo12+1_amd64.deb"}}}
	var rec store.Record
	recordDriver(&rec, d)
	if rec.BareMetal == nil || rec.BareMetal.Driver == nil || len(rec.BareMetal.Driver.Packages) != 2 || rec.BareMetal.Driver.Packages[0].Name != "linux-image-6.12.95+bpo-amd64" {
		t.Fatalf("%+v", rec.BareMetal)
	}
	if got := driverFromRecord(rec); !reflect.DeepEqual(got, d) {
		t.Errorf("from the record: %+v", got)
	}
	if driverFromRecord(store.Record{}) != nil {
		t.Error("a record with no driver step gave one")
	}
	recordDriver(&rec, nil)
	if driverFromRecord(rec) != nil {
		t.Error("nil did not clear the step")
	}
}

func TestDriverVerifyReadsTheKernelThatWillBoot(t *testing.T) {
	var rec store.Record
	recordDriver(&rec, &worker.DriverInstall{Mode: worker.DriverNewerKernel, Kernel: "6.1.0-56-cloud-amd64", Packages: extraPkg})
	booted := goodFacts()
	booted.Kernel = "6.12.95+bpo-amd64"
	c := &fakeBMChecker{facts: booted}
	if err := verifyBareMetalDriver(context.Background(), c, &rec, []string{"sdb"}, ""); err != nil {
		t.Fatal(err)
	}
	if c.calls != 1 || len(c.pkgs) != 0 || rec.BareMetal.Driver.BootKernel != "6.12.95+bpo-amd64" {
		t.Errorf("calls %d pkgs %v record %+v", c.calls, c.pkgs, rec.BareMetal.Driver)
	}
	// still the old kernel, which has no driver
	old := goodFacts()
	old.Kernel, old.HasIonic = "6.1.0-56-cloud-amd64", false
	if err := verifyBareMetalDriver(context.Background(), &fakeBMChecker{facts: old}, &rec, []string{"sdb"}, ""); help.CodeOf(err) != "bm-driver-not-in-boot-kernel" {
		t.Errorf("code %q (%v)", help.CodeOf(err), err)
	}
	if err := verifyBareMetalDriver(context.Background(), &fakeBMChecker{err: errors.New("boom")}, &rec, []string{"sdb"}, ""); err == nil {
		t.Error("a read failure passed")
	}
}
