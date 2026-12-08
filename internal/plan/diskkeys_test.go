package plan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func codesOf(errs []error) string {
	var c []string
	for _, e := range errs {
		c = append(c, help.CodeOf(e))
	}
	return strings.Join(c, ",")
}

func TestDiskKeysReadFromAPlanFile(t *testing.T) {
	p := validPlan()
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_ROOT"}, {Device: "/dev/sda2", From: "file:root.key", Kind: "luks"}, {Device: "all", From: "env:V2V_DISK_KEY_BL", Kind: "bitlocker"}}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Guest.DiskKeys) != 3 || got.Guest.DiskKeys[1].From != "file:root.key" || got.Guest.DiskKeys[2].Kind != "bitlocker" {
		t.Fatalf("disk keys %+v", got.Guest.DiskKeys)
	}
	if errs := got.Check("10.0.0.0/24"); len(errs) != 0 {
		t.Fatalf("a valid plan was refused: %v", errs)
	}
	j, _ := json.Marshal(got)
	if !strings.Contains(string(j), `"diskKeys":[{"device":"all","from":"env:V2V_DISK_KEY_ROOT"`) {
		t.Fatalf("json %s", j)
	}
}

func TestDiskKeyKindDefaultsToLuks(t *testing.T) {
	if (DiskKey{}).KindOrDefault() != "luks" || (DiskKey{Kind: "bitlocker"}).KindOrDefault() != "bitlocker" {
		t.Fatal("default kind")
	}
}

func TestDiskKeysAreValidated(t *testing.T) {
	cases := []struct {
		name string
		k    DiskKey
		ok   bool
	}{
		{"all env", DiskKey{Device: "all", From: "env:V2V_DISK_KEY_1"}, true},
		{"device path file", DiskKey{Device: "/dev/sda2", From: "file:key"}, true},
		{"mapper path", DiskKey{Device: "/dev/mapper/vg-root", From: "env:V2V_DISK_KEY_K", Kind: "luks"}, true},
		{"bitlocker", DiskKey{Device: "all", From: "env:V2V_DISK_KEY_K", Kind: "bitlocker"}, true},
		{"relative device", DiskKey{Device: "sda2", From: "env:V2V_DISK_KEY_K"}, false},
		{"empty device", DiskKey{From: "env:V2V_DISK_KEY_K"}, false},
		{"device with space", DiskKey{Device: "/dev/sd a", From: "env:V2V_DISK_KEY_K"}, false},
		{"device with dotdot", DiskKey{Device: "/dev/../etc/x", From: "env:V2V_DISK_KEY_K"}, false},
		{"device not under dev", DiskKey{Device: "/etc/passwd", From: "env:V2V_DISK_KEY_K"}, false},
		{"no scheme", DiskKey{Device: "all", From: "KEY"}, false},
		{"other scheme", DiskKey{Device: "all", From: "literal:hunter2"}, false},
		{"env bad name", DiskKey{Device: "all", From: "env:1BAD"}, false},
		{"env name with dash", DiskKey{Device: "all", From: "env:A-B"}, false},
		{"env empty", DiskKey{Device: "all", From: "env:"}, false},
		{"env outside the prefix", DiskKey{Device: "all", From: "env:IC_API_KEY"}, false},
		{"env prefix alone", DiskKey{Device: "all", From: "env:V2V_DISK_KEY_"}, false},
		{"file absolute", DiskKey{Device: "all", From: "file:/etc/passwd"}, false},
		{"file dotdot", DiskKey{Device: "all", From: "file:../x"}, false},
		{"file with slash", DiskKey{Device: "all", From: "file:sub/key"}, false},
		{"file dot", DiskKey{Device: "all", From: "file:."}, false},
		{"file empty", DiskKey{Device: "all", From: "file:"}, false},
		{"bad kind", DiskKey{Device: "all", From: "env:V2V_DISK_KEY_K", Kind: "veracrypt"}, false},
	}
	for _, c := range cases {
		p := validPlan()
		p.Guest.DiskKeys = []DiskKey{c.k}
		errs := p.Check("10.0.0.0/24")
		if c.ok && len(errs) != 0 {
			t.Errorf("%s: refused: %v", c.name, errs)
		}
		if !c.ok && codesOf(errs) != "disk-key-invalid" {
			t.Errorf("%s: want disk-key-invalid, got %q", c.name, codesOf(errs))
		}
	}
}

func TestDiskKeyRefusalNeverEchoesAFrom(t *testing.T) {
	p := validPlan()
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "literal:hunter2"}}
	errs := p.Check("10.0.0.0/24")
	if len(errs) != 1 || strings.Contains(errs[0].Error(), "hunter2") {
		t.Fatalf("a mistaken value must not be echoed: %v", errs)
	}
}

func TestPlanHoldsNoKeyValueField(t *testing.T) {
	p := validPlan()
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_ROOT"}}
	b, _ := Marshal(p)
	if _, err := Parse(b); err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(b), "from: env:V2V_DISK_KEY_ROOT", "from: env:V2V_DISK_KEY_ROOT\n      value: hunter2", 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("a plan with a key value field must not load")
	}
}

func TestOldPlansLoadWithNoDiskKeys(t *testing.T) {
	for _, name := range []string{"vsphere-cold.yaml", "vsphere-warm.yaml"} {
		p, err := Load("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Guest.DiskKeys) != 0 {
			t.Fatalf("%s: %+v", name, p.Guest.DiskKeys)
		}
		b, _ := Marshal(p)
		j, _ := json.Marshal(p)
		if strings.Contains(string(b), "diskKeys") || strings.Contains(string(j), "diskKeys") {
			t.Fatalf("%s: empty diskKeys written out", name)
		}
	}
}

func warnCodes(p Plan) []string {
	var c []string
	for _, w := range p.Warnings() {
		c = append(c, w.Code)
	}
	return c
}

func TestDiskKeyWarningsAppearWhenKeysAreSet(t *testing.T) {
	p := validPlan()
	for _, c := range warnCodes(p) {
		if strings.HasPrefix(c, "disk-key") {
			t.Fatalf("warning without keys: %s", c)
		}
	}
	p.Guest.DiskKeys = []DiskKey{{Device: "all", From: "env:V2V_DISK_KEY_K"}}
	var luks, bl *help.Message
	for _, w := range p.Warnings() {
		w := w
		switch w.Code {
		case "disk-key-boot-warning":
			luks = &w
		case "disk-key-bitlocker-warning":
			bl = &w
		}
	}
	if luks == nil || bl != nil {
		t.Fatalf("a luks key gives the luks warning only: %v", warnCodes(p))
	}
	for _, want := range []string{"serial console", "TPM", "Tang", "subnet"} {
		if !strings.Contains(luks.Message, want) {
			t.Errorf("luks warning lacks %q: %s", want, luks.Message)
		}
	}
	for _, e := range help.Entries() {
		if (e.Code == "disk-key-boot-warning" || e.Code == "disk-key-bitlocker-warning") && e.Kind != help.Warning {
			t.Fatalf("%s is a %v, want a warning", e.Code, e.Kind)
		}
	}
	p.Guest.DiskKeys = append(p.Guest.DiskKeys, DiskKey{Device: "all", From: "env:V2V_DISK_KEY_B", Kind: "bitlocker"})
	got := strings.Join(warnCodes(p), ",")
	if !strings.Contains(got, "disk-key-boot-warning") || !strings.Contains(got, "disk-key-bitlocker-warning") {
		t.Fatalf("both kinds: %s", got)
	}
}

// #293, #299: the BitLocker warning must not send people to suspend protection on the source when the worker cannot
// open a suspended volume; the prebuilt worker image can, and the warning names it.
func TestBitLockerWarningSaysNotToSuspendProtection(t *testing.T) {
	var text string
	for _, e := range help.Entries() {
		if e.Code == "disk-key-bitlocker-warning" {
			text = e.Template
		}
	}
	if !strings.Contains(text, "do not suspend") || strings.Contains(text, "unless it was suspended") || !strings.Contains(text, "V2V_WORKER_IMAGE") || !strings.Contains(text, "built before") {
		t.Errorf("warning text: %s", text)
	}
}

// #314: the BitLocker recovery screen shows on the VNC console only (B-13c: the serial console log stayed empty), it
// returns at every start of the new server, and the move's confirm step types the key for the first start only (owner decision, 28 Nov 2026).
func TestBitLockerWarningNamesTheVNCConsole(t *testing.T) {
	var text string
	for _, e := range help.Entries() {
		if e.Code == "disk-key-bitlocker-warning" {
			text = e.Template
		}
	}
	for _, want := range []string{"VNC console", "every start", "first start", "bitlockerAfterMove"} {
		if !strings.Contains(text, want) {
			t.Errorf("warning lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "serial console") {
		t.Errorf("warning still names the serial console: %s", text)
	}
}
