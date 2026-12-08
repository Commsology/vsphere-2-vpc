package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/pkgmirror"
)

// BareMetalFacts is what bm-check.sh reads from the copied disks of a guest bound for a bare metal server (spec 3.4,
// the checks marked "after first copy"). The script only reads. This type holds facts, not verdicts: the engine turns
// them into help codes.
type BareMetalFacts struct {
	// EFI is fallback when the boot disk has an EFI system partition holding \EFI\BOOT\BOOTX64.EFI, loader when it
	// holds the guest's own shim or GRUB instead (the tool can place the fallback copy, spec 3.7), and none otherwise,
	// which includes a disk with only a BIOS boot partition or an MBR boot sector.
	EFI string
	// Kernel is the version of the kernel GRUB boots by default: the one grubenv's next_entry, the saved entry (when
	// GRUB_DEFAULT is saved) or GRUB_DEFAULT names, by its version or by a numeric path looked up in grub.cfg; otherwise
	// the highest version that has both a /lib/modules folder and a /boot/vmlinuz, which GRUB lists first on Ubuntu and
	// Debian and the boot loader spec makes default on Red Hat. Empty when the guest has none.
	Kernel string
	// HasIonic and HasVMD say whether the default kernel has the network card driver and the vmd driver, as a module
	// or built in.
	HasIonic, HasVMD bool
	// FstabDevices are the devices the guest's file system table names by device name (/dev/sda1), not by UUID or label.
	FstabDevices []string
	// SourcesKept is how many of the guest's package sources the worker may contact, and DroppedSources the hosts of the
	// ones it may not (pkgmirror), with no login. Both are zero when no package was asked about.
	SourcesKept    int
	DroppedSources []string
	// PackageAvailable maps each package asked about, with {kernel} replaced, to whether the guest's own package
	// sources offer it. It is empty when the kernel has ionic, since then nothing is asked.
	PackageAvailable map[string]bool

	// NetTool is the network tool guest-fix.sh found in the guest (netplan, networkmanager, ifupdown or networkd), and
	// NetToolWhy says why it found none the tool can write a definition for. Both are empty when the probe did not run.
	NetTool, NetToolWhy string
	// PackagesReason says why the guest's package sources could not be read, when they could not: over a limit.
	PackagesReason string

	aptFiles map[string][]byte // /etc/apt and /usr/share/keyrings of the guest, as etc/apt/... and usr/share/keyrings/...
}

// PackageSources says which package sources of the guest the worker may contact: the mirrors of the guest's system, and
// the operator's own (V2V_BM_PACKAGE_MIRRORS). See pkgmirror.
type PackageSources struct {
	System  string
	Mirrors []string
}

var (
	// packageNameRE is a Debian package name, in which {kernel} stands for the default kernel's version, with an optional
	// @word that the name of the package's source must contain.
	packageNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9+.{}-]*(@[a-z0-9-]+)?$`)
)

// BareMetalCheck reads the copied disks devs (worker device names, the boot disk first) with libguestfs opened
// read-only. When the default kernel has no ionic, it also asks whether the guest's own package sources offer each of
// pkgs ({kernel} in a name stands for the kernel's version). Only the sources src allows are contacted. root is the
// guest's chosen root (ChooseRoot) or empty. Nothing is written to any disk.
func (s *Session) BareMetalCheck(ctx context.Context, devs []string, root string, pkgs []string, src PackageSources) (BareMetalFacts, error) {
	if len(devs) == 0 {
		return BareMetalFacts{}, fmt.Errorf("no disk to check")
	}
	for _, d := range devs {
		if !deviceRE.MatchString(d) {
			return BareMetalFacts{}, fmt.Errorf("unsafe device name %q", d)
		}
	}
	if _, err := RootArgs(root); err != nil {
		return BareMetalFacts{}, fmt.Errorf("could not check the guest for a bare metal server: %w", err)
	}
	for _, p := range pkgs {
		if !packageNameRE.MatchString(p) {
			return BareMetalFacts{}, fmt.Errorf("unsafe package name %q", p)
		}
	}
	fix, err := scripts.ReadFile("scripts/guest-fix.sh")
	if err != nil {
		return BareMetalFacts{}, err
	}
	out, err := s.run(ctx, "bm-check.sh", map[string]string{"DEVS": devPaths(devs), "ROOT": root, "PKGS": strings.Join(pkgs, " "), "FIX_SCRIPT": string(fix)})
	if err != nil {
		return BareMetalFacts{}, fmt.Errorf("could not check the guest for a bare metal server: %w", err)
	}
	f, err := ParseBareMetalFacts(out)
	if err != nil || len(pkgs) == 0 || f.HasIonic {
		return f, err
	}
	if err := s.askPackages(ctx, &f, pkgs, src); err != nil {
		return f, fmt.Errorf("could not check the guest's package sources: %w", err)
	}
	return f, nil
}

// askPackages filters the guest's package sources, and has the worker ask apt about pkgs through the ones that remain.
func (s *Session) askPackages(ctx context.Context, f *BareMetalFacts, pkgs []string, src PackageSources) error {
	names := make([]string, len(pkgs))
	for i, p := range pkgs {
		names[i] = strings.ReplaceAll(p, "{kernel}", f.Kernel)
		f.PackageAvailable[names[i]] = false
	}
	if f.PackagesReason != "" {
		return nil
	}
	b64, res, err := s.allowedAptTree(*f, src)
	f.SourcesKept, f.DroppedSources = res.Kept, res.Dropped
	if err != nil || res.Kept == 0 || f.Kernel == "" {
		return err
	}
	body, err := mirrorScript("bm-pkg-probe.sh")
	if err != nil {
		return err
	}
	out, err := s.R.RunInput(ctx, envHeader(map[string]string{"PKGS": strings.Join(names, " ")})+body, strings.NewReader(b64))
	if err != nil {
		return err
	}
	probed, err := ParseBareMetalFacts("efi none\n" + out)
	if err != nil {
		return err
	}
	for k, v := range probed.PackageAvailable {
		f.PackageAvailable[k] = v
	}
	f.PackagesReason = probed.PackagesReason
	return nil
}

// allowedAptTree filters the guest's package sources (pkgmirror) and packs what remains, with the guest's keyrings, as
// the gzip tar in base64 that bm-pkg-probe.sh and bm-driver-fetch.sh read. The tree is empty of sources when none is kept.
func (s *Session) allowedAptTree(f BareMetalFacts, src PackageSources) (string, pkgmirror.Result, error) {
	resolve := s.Resolve
	if resolve == nil {
		resolve = net.LookupIP
	}
	res := pkgmirror.Filter(src.System, src.Mirrors, f.aptFiles, resolve)
	tree := map[string][]byte{}
	for name, data := range res.Files {
		tree[name] = data
	}
	for name, data := range f.aptFiles {
		switch {
		case strings.HasPrefix(name, "etc/apt/trusted.gpg.d/"), strings.HasPrefix(name, "etc/apt/keyrings/"), strings.HasPrefix(name, "usr/share/keyrings/"):
			tree[name] = data
		}
	}
	b64, err := packTree(tree)
	return b64, res, err
}

// packTree makes the gzip tar, in base64, that bm-pkg-probe.sh reads. A source file is stored at sources.list or
// sources.list.d/<name>, trusted keys at trusted.gpg.d/<name>, and every keyring at keys/<name>.
func packTree(files map[string][]byte) (string, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		dst := ""
		switch {
		case n == "etc/apt/sources.list":
			dst = "sources.list"
		case strings.HasPrefix(n, "etc/apt/sources.list.d/"):
			if !pkgmirror.SafeSourceName(strings.TrimPrefix(n, "etc/apt/sources.list.d/")) {
				continue
			}
			dst = "sources.list.d/" + path.Base(n)
		case strings.HasPrefix(n, "etc/apt/trusted.gpg.d/"):
			dst = "trusted.gpg.d/" + path.Base(n)
		case strings.HasPrefix(n, "etc/apt/keyrings/"), strings.HasPrefix(n, "usr/share/keyrings/"):
			dst = "keys/" + path.Base(n)
		default:
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: dst, Mode: 0o644, Size: int64(len(files[n])), Typeflag: tar.TypeReg}); err != nil {
			return "", err
		}
		if _, err := tw.Write(files[n]); err != nil {
			return "", err
		}
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

const (
	maxAptFile  = 4 << 20
	maxAptTotal = 16 << 20
	maxAptFiles = 500
	// maxAptLine is the longest apt-etc or apt-keys line read: a gzip of maxAptTotal bytes in base64, and some slack.
	maxAptLine = maxAptTotal*4/3 + 1024
)

// untarApt reads a gzip tar in base64 from the guest, whose disk is not trusted, into regular files under prefix.
// A link, a path that leaves the folder and anything over the limits is refused or skipped.
func untarApt(b64, prefix string) (map[string][]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("the guest's apt files are not base64: %w", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("the guest's apt files are not gzip: %w", err)
	}
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	total := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return nil, fmt.Errorf("the guest's apt files are not a tar file: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if h.Size > maxAptFile {
			return nil, fmt.Errorf("%s in the guest's apt settings is larger than %d MiB", path.Base(h.Name), maxAptFile>>20)
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." || name == ".." || strings.HasPrefix(name, "../") || strings.HasPrefix(name, "/") {
			continue
		}
		if len(files) >= maxAptFiles {
			return nil, fmt.Errorf("the guest's apt settings have more than %d files", maxAptFiles)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxAptFile+1))
		if err != nil {
			return nil, err
		}
		if total += len(data); total > maxAptTotal {
			return nil, fmt.Errorf("the guest's apt files are over %d MiB", maxAptTotal>>20)
		}
		files[prefix+name] = data
	}
}

// ParseBareMetalFacts reads the output of bm-check.sh.
func ParseBareMetalFacts(out string) (BareMetalFacts, error) {
	f := BareMetalFacts{PackageAvailable: map[string]bool{}}
	f.aptFiles = map[string][]byte{}
	seenEFI := false
	for _, l := range strings.Split(out, "\n") {
		if (strings.HasPrefix(l, "apt-etc ") || strings.HasPrefix(l, "apt-keys ")) && len(l) > maxAptLine {
			f.PackagesReason = "the guest's apt settings are larger than the limit"
			continue
		}
		w := strings.Fields(l)
		if len(w) == 0 {
			continue
		}
		switch {
		case w[0] == "efi" && len(w) == 2:
			switch w[1] {
			case "fallback", "loader", "none":
				f.EFI, seenEFI = w[1], true
			default:
				return f, fmt.Errorf("the check reported an unknown boot partition state %q", w[1])
			}
		case w[0] == "net-tool" && len(w) >= 2:
			if why, ok := strings.CutPrefix(strings.TrimSpace(strings.TrimPrefix(l, "net-tool")), "unsupported:"); ok {
				f.NetToolWhy = why
			} else {
				f.NetTool = w[1]
			}
		case w[0] == "kernel" && len(w) == 2:
			if w[1] != "none" {
				f.Kernel = w[1]
			}
		case w[0] == "module" && len(w) == 3:
			switch w[1] {
			case "ionic":
				f.HasIonic = w[2] == "yes"
			case "vmd":
				f.HasVMD = w[2] == "yes"
			}
		case w[0] == "fstab-device" && len(w) >= 2:
			f.FstabDevices = append(f.FstabDevices, w[1])
		case (w[0] == "apt-etc" || w[0] == "apt-keys") && len(w) == 2:
			prefix := "etc/apt/"
			if w[0] == "apt-keys" {
				prefix = "usr/share/keyrings/"
			}
			if w[1] == "over-limit" {
				f.PackagesReason = "the guest's apt settings are larger than the limit"
				break
			}
			files, err := untarApt(w[1], prefix)
			if err != nil {
				f.PackagesReason = err.Error()
				break
			}
			for k, v := range files {
				f.aptFiles[k] = v
			}
		case strings.HasPrefix(l, "probe-failed "):
			f.PackagesReason = strings.TrimPrefix(l, "probe-failed ")
		case w[0] == "pkg" && len(w) == 3:
			f.PackageAvailable[w[1]] = w[2] == "yes"
		}
	}
	if !seenEFI {
		return f, fmt.Errorf("the check did not say whether the boot disk has an EFI system partition: %q", out)
	}
	return f, nil
}
