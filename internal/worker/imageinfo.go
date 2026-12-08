package worker

import (
	"encoding/json"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// CheckImageInfo reads the output of `qemu-img info --output=json -f vmdk <file>` and refuses an image that reaches
// outside its own file: one with a backing file, or whose extents are not the file itself. A monolithic stream-optimised
// VMDK, which is what an OVA holds, has a single embedded extent, the file. An image from an OVA is untrusted: a VMDK
// descriptor can name any file on the worker as an extent, and the conversion would write its content onto the volume.
// The worker's fetch script applies this rule to the same output; this is the rule in one place, tested on sample output.
func CheckImageInfo(infoJSON []byte, file string) error {
	var info struct {
		Format          string `json:"format"`
		BackingFilename string `json:"backing-filename"`
		FullBacking     string `json:"full-backing-filename"`
		FormatSpecific  struct {
			Data struct {
				Extents []struct {
					Filename string `json:"filename"`
				} `json:"extents"`
			} `json:"data"`
		} `json:"format-specific"`
	}
	if err := json.Unmarshal(infoJSON, &info); err != nil {
		return help.Errorf("ova-member-unsafe", "qemu-img gave no readable description of the disk image")
	}
	switch {
	case info.Format != "vmdk":
		return help.Errorf("ova-member-unsafe", "the disk image is not a VMDK")
	case info.BackingFilename != "" || info.FullBacking != "":
		return help.Errorf("ova-member-unsafe", "the disk image names a backing file")
	}
	ext := info.FormatSpecific.Data.Extents
	if len(ext) != 1 || ext[0].Filename != file {
		return help.Errorf("ova-member-unsafe", "the disk image has an extent that is not the disk file itself")
	}
	return nil
}

// CheckDiskInfo reads the output of `qemu-img info --output=json -f <format> <file>` for a disk that is read from a file
// the worker does not control, and refuses an image that reaches outside its own file. format is vmdk, vhdx or vpc.
// A VMDK has the rule of CheckImageInfo. A VHDX or a VHD is one file: its format must be the one the control side
// named, it must have no backing file, and any extent that qemu-img lists must be the file itself.
func CheckDiskInfo(infoJSON []byte, file, format string) error {
	switch format {
	case "vmdk":
		return CheckImageInfo(infoJSON, file)
	case "vhdx", "vpc":
	default:
		return help.Errorf("hyperv-disk-image-unsafe", "the disk format is not one the worker reads")
	}
	var info struct {
		Format          string `json:"format"`
		BackingFilename string `json:"backing-filename"`
		FullBacking     string `json:"full-backing-filename"`
		FormatSpecific  struct {
			Data struct {
				Extents []struct {
					Filename string `json:"filename"`
				} `json:"extents"`
			} `json:"data"`
		} `json:"format-specific"`
	}
	if err := json.Unmarshal(infoJSON, &info); err != nil {
		return help.Errorf("hyperv-disk-image-unsafe", "qemu-img gave no readable description of the disk image")
	}
	switch {
	case info.Format != format:
		return help.Errorf("hyperv-disk-image-unsafe", "the disk image is a "+info.Format+" image, not a "+format+" image")
	case info.BackingFilename != "" || info.FullBacking != "":
		return help.Errorf("hyperv-disk-image-unsafe", "the disk image names a backing file")
	}
	for _, e := range info.FormatSpecific.Data.Extents {
		if e.Filename != file {
			return help.Errorf("hyperv-disk-image-unsafe", "the disk image has an extent that is not the disk file itself")
		}
	}
	return nil
}
