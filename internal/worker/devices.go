// Copied from veeam-vpc-restore@14e0e58 internal/worker/devices.go; changed: import path; the comment says the tool converts and fixes the guest.

// Package worker drives the worker VSI over SSH: it finds which device is which,
// converts and fixes the guest and flushes the written volumes. The shell steps
// are embedded in the binary.
package worker

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

const bytesPerGiB = int64(1) << 30

// Device is one disk the worker sees.
type Device struct {
	Name      string
	SizeBytes int64
	Serial    string
	Vendor    string
	Tran      string
	// PTUUID is the partition table identifier lsblk reports: for a GPT disk, the disk GUID.
	PTUUID string
}

func (d Device) presented() bool { return d.Tran == "iscsi" }

var pairRE = regexp.MustCompile(`(\w+)="([^"]*)"`)

// ParseDevices reads `lsblk -dn -b -P -o NAME,SIZE,SERIAL,VENDOR,TRAN,TYPE,PTUUID`. Only disks are returned.
func ParseDevices(out string) ([]Device, error) {
	var devs []Device
	lines := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines++
		kv := map[string]string{}
		for _, m := range pairRE.FindAllStringSubmatch(line, -1) {
			kv[m[1]] = strings.TrimSpace(m[2])
		}
		if kv["NAME"] == "" {
			return nil, fmt.Errorf("could not read the worker's device list: %q", line)
		}
		if kv["TYPE"] != "disk" {
			continue
		}
		size, err := strconv.ParseInt(kv["SIZE"], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("could not read the size of device %s", kv["NAME"])
		}
		devs = append(devs, Device{Name: kv["NAME"], SizeBytes: size, Serial: kv["SERIAL"], Vendor: kv["VENDOR"], Tran: kv["TRAN"], PTUUID: kv["PTUUID"]})
	}
	if lines == 0 {
		return nil, fmt.Errorf("the worker listed no devices")
	}
	return devs, nil
}

func lunOf(serial string) (int, bool) {
	i := strings.LastIndex(serial, "-")
	if i < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(serial[i+1:])
	return n, err == nil
}

func describePresented(pres []Device) string {
	var seen []string
	for _, dev := range pres {
		seen = append(seen, fmt.Sprintf("%s %d bytes serial %s partition table ID %q", dev.Name, dev.SizeBytes, dev.Serial, dev.PTUUID))
	}
	return strings.Join(seen, "; ")
}

// MatchPresented finds, for each plan disk, the presented iSCSI disk that holds it. VBR does not present disks in
// the order the plan names them (P-03b, B-66), so the plan's order is never used. A disk is found by its size, and
// size is always checked. When two or more disks share a size, size cannot settle it, and the worker uses the order
// of VBR's own list of the mount's disks (vbrOrder, the names in the order VBR gives them): the Nth disk in that list is
// the disk at the Nth LUN, the number at the end of the presented disk's serial. When the group holds both a
// partitioned disk (named by a GUID) and a whole disk (named DEV__...), each presented disk must also have or lack a
// partition table as its name says. Anything else is an error, so no volume is written from the wrong disk.
func MatchPresented(devs []Device, disks []plan.Disk, vbrOrder []string) (map[string]Device, error) {
	var pres []Device
	for _, dev := range devs {
		if dev.presented() {
			pres = append(pres, dev)
		}
	}
	// the presented disks in LUN order, when every serial carries a LUN
	byLUN := append([]Device(nil), pres...)
	luns := true
	for _, dev := range byLUN {
		if _, ok := lunOf(dev.Serial); !ok {
			luns = false
		}
	}
	if luns {
		sort.SliceStable(byLUN, func(i, j int) bool { a, _ := lunOf(byLUN[i].Serial); b, _ := lunOf(byLUN[j].Serial); return a < b })
	}
	rankOf := func(name string) int {
		for i, n := range vbrOrder {
			if n == name {
				return i
			}
		}
		return -1
	}
	ambiguous := func(d plan.Disk) error {
		return fmt.Errorf("the worker sees more than one presented disk of %d bytes, so disk %s cannot be told apart (presented: %s)", d.SizeBytes, d.Name, describePresented(pres))
	}
	out := map[string]Device{}
	for _, d := range disks {
		if _, done := out[d.Name]; done {
			continue
		}
		var group []plan.Disk
		for _, o := range disks {
			if o.SizeBytes == d.SizeBytes {
				group = append(group, o)
			}
		}
		var cands []Device
		for _, dev := range pres {
			if dev.SizeBytes == d.SizeBytes {
				cands = append(cands, dev)
			}
		}
		switch {
		case len(cands) < len(group):
			return nil, fmt.Errorf("the worker does not see a presented disk of %d bytes for disk %s", d.SizeBytes, d.Name)
		case len(group) == 1 && len(cands) == 1:
			out[d.Name] = cands[0]
			continue
		case !luns || len(byLUN) != len(vbrOrder):
			return nil, ambiguous(d)
		}
		used := map[string]bool{}
		for _, g := range group {
			rank := rankOf(g.Name)
			if rank < 0 || rank >= len(byLUN) || byLUN[rank].SizeBytes != g.SizeBytes || used[byLUN[rank].Name] {
				return nil, ambiguous(d)
			}
			used[byLUN[rank].Name] = true
			out[g.Name] = byLUN[rank]
		}
		kinds := map[string]bool{}
		for _, g := range group {
			kinds[plan.AgentDiskKind(g.Name)] = true
		}
		if len(kinds) > 1 && !kinds[""] {
			for _, g := range group {
				dev := out[g.Name]
				if want := plan.AgentDiskKind(g.Name) == plan.DiskPartitioned; want != (dev.PTUUID != "") {
					return nil, fmt.Errorf("VBR's order of the disks does not agree with the presented disks of %d bytes: disk %s should have a partition table: %v, but %s has one: %v (presented: %s)",
						d.SizeBytes, g.Name, want, dev.Name, dev.PTUUID != "", describePresented(pres))
				}
			}
		}
	}
	return out, nil
}

// TargetVolume is a volume attached to the worker for one plan disk.
type TargetVolume struct {
	DiskName     string
	AttachmentID string
	CapacityGB   int
}

// MatchTargets finds the device of each attached target volume by serial number,
// the first 20 characters of its attachment id (P-05), never by attach order.
func MatchTargets(devs []Device, vols []TargetVolume) (map[string]Device, error) {
	out := map[string]Device{}
	for _, v := range vols {
		serial := vpc.SerialOf(v.AttachmentID)
		var found *Device
		for i := range devs {
			if !devs[i].presented() && devs[i].Serial == serial {
				found = &devs[i]
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("the worker does not see the volume for disk %s (serial %s)", v.DiskName, serial)
		}
		if want := int64(v.CapacityGB) * bytesPerGiB; found.SizeBytes != want {
			return nil, fmt.Errorf("the device %s for disk %s has size %d bytes, but the volume should be %d", found.Name, v.DiskName, found.SizeBytes, want)
		}
		out[v.DiskName] = *found
	}
	return out, nil
}
