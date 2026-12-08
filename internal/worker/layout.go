// Copied from veeam-vpc-restore@14e0e58 internal/worker/layout.go; changed: none.

package worker

import (
	"encoding/json"
	"errors"
	"strings"
)

const (
	guidBIOSBoot = "21686148-6449-6E6F-744E-656564454649"
	guidEFI      = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
)

// ParseBootLayout turns `sfdisk --json` output of the boot disk into a boot layout:
// mbr, gpt-bios-efi, gpt-bios or gpt-efi (spec 5.2 step 3).
func ParseBootLayout(sfdiskJSON string) (string, error) {
	var t struct {
		Table struct {
			Label      string `json:"label"`
			Partitions []struct {
				Type string `json:"type"`
			} `json:"partitions"`
		} `json:"partitiontable"`
	}
	if err := json.Unmarshal([]byte(sfdiskJSON), &t); err != nil {
		return "", errors.New("could not read the partition table of the boot disk")
	}
	switch strings.ToLower(t.Table.Label) {
	case "dos":
		return "mbr", nil
	case "gpt":
		var bios, efi bool
		for _, p := range t.Table.Partitions {
			switch strings.ToUpper(p.Type) {
			case guidBIOSBoot:
				bios = true
			case guidEFI:
				efi = true
			}
		}
		switch {
		case bios && efi:
			return "gpt-bios-efi", nil
		case bios:
			return "gpt-bios", nil
		case efi:
			return "gpt-efi", nil
		}
		return "", errors.New("the boot disk has a GPT with neither a BIOS boot partition nor an EFI partition, so it cannot boot")
	}
	return "", errors.New("the boot disk has no partition table the worker recognises")
}
