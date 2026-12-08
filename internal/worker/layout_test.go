// Copied from veeam-vpc-restore@14e0e58 internal/worker/layout_test.go; changed: none.

package worker

import "testing"

func TestParseBootLayout(t *testing.T) {
	const biosBoot = "21686148-6449-6E6F-744E-656564454649"
	const esp = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
	const linux = "0FC63DAF-8483-4772-8E79-3D69D8477DE4"
	gpt := func(types ...string) string {
		s := `{"partitiontable":{"label":"gpt","id":"x","device":"/dev/sda","unit":"sectors","partitions":[`
		for i, ty := range types {
			if i > 0 {
				s += ","
			}
			s += `{"node":"/dev/sda1","start":2048,"size":4096,"type":"` + ty + `","uuid":"u"}`
		}
		return s + `]}}`
	}
	cases := []struct {
		name, json, want string
		wantErr          bool
	}{
		{"mbr", `{"partitiontable":{"label":"dos","id":"0x1","device":"/dev/sda","partitions":[{"node":"/dev/sda1","start":2048,"size":100,"type":"83","bootable":true}]}}`, "mbr", false},
		{"gpt with both", gpt(biosBoot, esp, linux), "gpt-bios-efi", false},
		{"gpt lower case guid", gpt("21686148-6449-6e6f-744e-656564454649", "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"), "gpt-bios-efi", false},
		{"gpt bios only", gpt(biosBoot, linux), "gpt-bios", false},
		{"gpt efi only", gpt(esp, linux), "gpt-efi", false},
		{"gpt with neither", gpt(linux), "", true},
		{"no partition table", `{}`, "", true},
		{"not json", `nope`, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseBootLayout(c.json)
			if (err != nil) != c.wantErr || got != c.want {
				t.Fatalf("got %q, %v; want %q (err %v)", got, err, c.want, c.wantErr)
			}
		})
	}
}
