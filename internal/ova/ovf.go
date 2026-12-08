package ova

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// The OVF elements this package reads, matched by local name so any version of the OVF and VMware namespaces reads.
type envelope struct {
	Files   []ovfFile `xml:"References>File"`
	Disks   []ovfDisk `xml:"DiskSection>Disk"`
	Systems []struct {
		OS struct {
			OSType      string `xml:"osType,attr"`
			Description string `xml:"Description"`
		} `xml:"OperatingSystemSection"`
		Hardware struct {
			Items   []ovfItem   `xml:"Item"`
			Configs []ovfConfig `xml:"Config"`
			Extra   []ovfConfig `xml:"ExtraConfig"`
		} `xml:"VirtualHardwareSection"`
	} `xml:"VirtualSystem"`
}

type ovfFile struct {
	ID   string `xml:"id,attr"`
	Href string `xml:"href,attr"`
	Size string `xml:"size,attr"`
}

type ovfDisk struct {
	Capacity string `xml:"capacity,attr"`
	Units    string `xml:"capacityAllocationUnits,attr"`
	FileRef  string `xml:"fileRef,attr"`
}

type ovfItem struct {
	Type     int    `xml:"ResourceType"`
	Quantity string `xml:"VirtualQuantity"`
	Units    string `xml:"AllocationUnits"`
}

type ovfConfig struct {
	Key   string `xml:"key,attr"`
	Value string `xml:"value,attr"`
}

func invalid(format string, a ...any) error {
	return help.Errorf("ova-ovf-invalid", fmt.Errorf(format, a...))
}

// parseOVF reads the descriptor's disks, firmware, guest type, CPUs, memory and network cards.
func parseOVF(b []byte) (Descriptor, error) {
	var env envelope
	if err := xml.Unmarshal(b, &env); err != nil {
		return Descriptor{}, help.Errorf("ova-ovf-invalid", err)
	}
	if len(env.Systems) != 1 {
		return Descriptor{}, invalid("it describes %d virtual machines, and the tool moves one", len(env.Systems))
	}
	sys := env.Systems[0]
	d := Descriptor{Firmware: "bios", OSType: strings.TrimSpace(sys.OS.OSType), OSDescription: strings.TrimSpace(sys.OS.Description)}
	files := map[string]ovfFile{}
	for _, f := range env.Files {
		files[f.ID] = f
	}
	for i, disk := range env.Disks {
		f, ok := files[disk.FileRef]
		if !ok {
			return Descriptor{}, invalid("disk %d names file %q, which the descriptor does not list", i+1, disk.FileRef)
		}
		capacity, err := sizeIn(disk.Capacity, disk.Units, 1)
		if err != nil {
			return Descriptor{}, invalid("disk %d capacity: %v", i+1, err)
		}
		var size int64
		if f.Size != "" {
			if size, err = strconv.ParseInt(strings.TrimSpace(f.Size), 10, 64); err != nil {
				return Descriptor{}, invalid("file %q size %q is not a number", f.Href, f.Size)
			}
		}
		d.Disks = append(d.Disks, Disk{File: f.Href, CapacityBytes: capacity, FileSizeBytes: size})
	}
	if len(d.Disks) == 0 {
		return Descriptor{}, invalid("it lists no disks")
	}
	for _, it := range sys.Hardware.Items {
		switch it.Type {
		case 3:
			n, err := strconv.Atoi(strings.TrimSpace(it.Quantity))
			if err != nil || n < 1 {
				return Descriptor{}, invalid("the CPU count %q is not a number", it.Quantity)
			}
			d.CPUs += n
		case 4:
			b, err := sizeIn(it.Quantity, it.Units, 1<<20)
			if err != nil {
				return Descriptor{}, invalid("the memory size: %v", err)
			}
			d.MemoryMB += int(b >> 20)
		case 10:
			d.NICs++
		}
	}
	for _, c := range append(sys.Hardware.Configs, sys.Hardware.Extra...) {
		if c.Key == "firmware" && strings.EqualFold(c.Value, "efi") {
			d.Firmware = "efi"
		}
	}
	return d, nil
}

// sizeIn is a quantity in bytes. units is the OVF's "byte * 2^30" form, or empty for defaultUnit bytes per unit.
func sizeIn(quantity, units string, defaultUnit int64) (int64, error) {
	q, err := strconv.ParseInt(strings.TrimSpace(quantity), 10, 64)
	if err != nil || q < 0 {
		return 0, fmt.Errorf("%q is not a size", quantity)
	}
	unit := defaultUnit
	if u := strings.ReplaceAll(strings.TrimSpace(units), " ", ""); u != "" {
		base, exp, ok := strings.Cut(u, "*")
		if base != "byte" {
			return 0, fmt.Errorf("the unit %q is not one the tool reads", units)
		}
		unit = 1
		if ok {
			b, e, found := strings.Cut(exp, "^")
			n, err1 := strconv.ParseInt(e, 10, 64)
			if !found || b != "2" || err1 != nil || n < 0 || n > 40 {
				return 0, errors.New("the unit " + strconv.Quote(units) + " is not one the tool reads")
			}
			unit = 1 << n
		}
	}
	return q * unit, nil
}
