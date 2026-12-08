package worker

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/pkgmirror"
)

// DriverCache is the folder on the worker that holds the network card driver packages from the fetch before switchover
// to the install after the final pass (spec 3.7, D125).
const DriverCache = "/scratch/v2v-bm-driver"

// The driver step's modes: which packages it may add (plan nicDriver, spec 3.7).
const (
	DriverSameKernel  = "same-kernel"
	DriverNewerKernel = "newer-kernel"
)

// DriverPackage is a package the network card driver step adds to a guest: its name and version, and its file in
// DriverCache.
type DriverPackage struct {
	Name, Version, File string
}

var (
	kernelRE     = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
	debFileRE    = regexp.MustCompile(`^[A-Za-z0-9.+~%_-]+_[A-Za-z0-9.+~%_-]+\.deb$`)
	debNameRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*$`)
	debVersionRE = regexp.MustCompile(`^[A-Za-z0-9.+~:-]+$`)
)

// FetchDriverPackages fetches into DriverCache the packages that give the guest's default kernel (facts.Kernel) its
// network card driver, before switchover: pkgs as BareMetalCheck takes them ({kernel} is the kernel's version, name@word
// a package from the source whose suite has the word), through only the guest's sources that src allows, with apt
// verifying every signature. apt works out what to fetch against the guest's own installed packages, read from the
// copied disks devs (boot disk first) without writing to them. mode is DriverSameKernel or DriverNewerKernel: under
// same-kernel no other kernel version may be fetched; under newer-kernel a newer kernel must be. facts is what
// BareMetalCheck returned; when its kernel has ionic, nothing is fetched and nil is returned.
func (s *Session) FetchDriverPackages(ctx context.Context, devs []string, root string, facts BareMetalFacts, pkgs []string, mode string, src PackageSources) ([]DriverPackage, error) {
	if len(devs) == 0 {
		return nil, fmt.Errorf("no disk to read the guest's packages from")
	}
	for _, d := range devs {
		if !deviceRE.MatchString(d) {
			return nil, fmt.Errorf("unsafe device name %q", d)
		}
	}
	if _, err := RootArgs(root); err != nil {
		return nil, fmt.Errorf("could not fetch the driver packages: %w", err)
	}
	if mode != DriverSameKernel && mode != DriverNewerKernel {
		return nil, fmt.Errorf("unknown driver mode %q", mode)
	}
	if !kernelRE.MatchString(facts.Kernel) {
		return nil, fmt.Errorf("the guest's kernel %q is not a kernel version", facts.Kernel)
	}
	names := make([]string, len(pkgs))
	for i, p := range pkgs {
		if !packageNameRE.MatchString(p) {
			return nil, fmt.Errorf("unsafe package name %q", p)
		}
		names[i] = strings.ReplaceAll(p, "{kernel}", facts.Kernel)
	}
	if facts.HasIonic {
		return nil, nil
	}
	if facts.PackagesReason != "" {
		return nil, fmt.Errorf("the guest's package sources could not be read: %s", facts.PackagesReason)
	}
	b64, res, err := s.allowedAptTree(facts, src)
	if err != nil {
		return nil, err
	}
	if res.Kept == 0 {
		return nil, fmt.Errorf("none of the guest's package sources may be used (dropped: %s)", strings.Join(res.Dropped, ", "))
	}
	body, err := mirrorScript("bm-driver-fetch.sh")
	if err != nil {
		return nil, err
	}
	env := map[string]string{"DEVS": devPaths(devs), "ROOT": root, "PKGS": strings.Join(names, " "), "KERNEL": facts.Kernel, "NIC_DRIVER": mode, "CACHE": DriverCache, "KEYS_DIR": pkgmirror.KeysDir}
	out, err := s.R.RunInput(ctx, envHeader(env)+body, strings.NewReader(b64))
	if err != nil {
		return nil, fmt.Errorf("could not fetch the driver packages: %w", err)
	}
	return parseDriverFetch(out)
}

// parseDriverFetch reads the output of bm-driver-fetch.sh.
func parseDriverFetch(out string) ([]DriverPackage, error) {
	var got []DriverPackage
	for _, l := range strings.Split(out, "\n") {
		if why, ok := strings.CutPrefix(strings.TrimSpace(l), "fetch-failed "); ok {
			return nil, fmt.Errorf("the driver packages were not fetched: %s", why)
		}
		w := strings.Fields(l)
		if len(w) != 4 || w[0] != "deb" {
			continue
		}
		if !debFileRE.MatchString(w[1]) || !debNameRE.MatchString(w[2]) || !debVersionRE.MatchString(w[3]) {
			return nil, fmt.Errorf("the driver fetch named an unsafe package %q", strings.Join(w[1:], " "))
		}
		got = append(got, DriverPackage{Name: w[2], Version: w[3], File: w[1]})
	}
	if len(got) == 0 {
		return nil, fmt.Errorf("the driver fetch reported no package")
	}
	return got, nil
}

// DriverInstall is the network card driver step after the final pass: the packages fetched into DriverCache before
// switchover, installed in the guest with no network, by fix-guest.sh before guest-fix.sh.
type DriverInstall struct {
	Mode     string // DriverSameKernel or DriverNewerKernel
	Kernel   string // the kernel GRUB boots before the step (BareMetalFacts.Kernel)
	Packages []DriverPackage
}

// driverEnv checks d and returns the variables fix-guest.sh takes for it.
func driverEnv(d DriverInstall) (map[string]string, error) {
	if d.Mode != DriverSameKernel && d.Mode != DriverNewerKernel {
		return nil, fmt.Errorf("unknown driver mode %q", d.Mode)
	}
	if !kernelRE.MatchString(d.Kernel) {
		return nil, fmt.Errorf("the guest's kernel %q is not a kernel version", d.Kernel)
	}
	if len(d.Packages) == 0 {
		return nil, fmt.Errorf("the driver step has no package to install")
	}
	files := make([]string, len(d.Packages))
	for i, p := range d.Packages {
		if !debFileRE.MatchString(p.File) {
			return nil, fmt.Errorf("unsafe package file %q", p.File)
		}
		files[i] = p.File
	}
	body, err := scripts.ReadFile("scripts/bm-driver-install.sh")
	if err != nil {
		return nil, err
	}
	return map[string]string{"DRIVER_DIR": DriverCache, "DRIVER_FILES": strings.Join(files, "\n"), "DRIVER_KERNEL": d.Kernel,
		"DRIVER_MODE": d.Mode, "DRIVER_SCRIPT": string(body)}, nil
}

// driverGuestNewer reads the result of a driver step that stopped because the guest has a newer version of a package than
// the one fetched: VVR_BM_DRIVER=guest-newer:<package> <guest version> <fetched version>.
func driverGuestNewer(out string) (pkg, guest, fetched string, ok bool) {
	for _, l := range strings.Split(out, "\n") {
		v, found := strings.CutPrefix(strings.TrimSpace(l), "VVR_BM_DRIVER=guest-newer:")
		if !found {
			continue
		}
		if f := strings.Fields(v); len(f) == 3 {
			return f[0], f[1], f[2], true
		}
	}
	return "", "", "", false
}

// driverFailure returns why the driver step failed, from fix-guest.sh's output, or an empty string when it reports the
// driver installed.
func driverFailure(out string) string {
	for _, l := range strings.Split(out, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(l), "VVR_BM_DRIVER=")
		if !ok {
			continue
		}
		if why, failed := strings.CutPrefix(v, "failed:"); failed {
			return why
		}
		if strings.HasPrefix(v, "installed:") {
			return ""
		}
		return "the step reported " + v
	}
	return "the step reported nothing"
}
