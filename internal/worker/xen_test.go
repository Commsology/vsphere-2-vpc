package worker

import (
	"context"
	"strings"
	"testing"
)

// S-515 W1: a Classic Windows server blue-screens on VPC (stop 0x0000DEAD, xen.sys) unless its Xen drivers are switched
// off in the converted copy. The change is made to the converted copy only, never to the source.
func TestXenRegSwitchesOffEachXenServiceGiven(t *testing.T) {
	reg := xenReg([]string{"xenbus", "xenvbd"})
	for _, want := range []string{
		"Windows Registry Editor Version 5.00",
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\xenbus]`,
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\xenvbd]`,
		`"Start"=dword:00000004`,
	} {
		if !strings.Contains(reg, want) {
			t.Errorf("reg lacks %q:\n%s", want, reg)
		}
	}
	if strings.Contains(reg, `Services\xenfilt`) {
		t.Error("a service that was not given must not be written: a key made for a guest without Xen would be a stray service")
	}
}

func TestXenRegDeletesTheUpperFilterInBothClasses(t *testing.T) {
	reg := xenReg([]string{"xenfilt"})
	for _, class := range []string{"{4d36e96a-e325-11ce-bfc1-08002be10318}", "{4d36e97d-e325-11ce-bfc1-08002be10318}"} {
		if !strings.Contains(reg, `[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Control\Class\`+class+`]`) {
			t.Errorf("no class %s", class)
		}
	}
	if strings.Count(reg, `"UpperFilters"=-`) != 2 {
		t.Errorf("want UpperFilters deleted twice:\n%s", reg)
	}
}

func TestXenRegIsEmptyWhenTheGuestHasNoXen(t *testing.T) {
	if got := xenReg(nil); got != "" {
		t.Errorf("a guest with no Xen drivers must get no change, got:\n%s", got)
	}
}

func TestEveryXenServiceOfTheSpikeIsNamed(t *testing.T) {
	for _, s := range strings.Fields("xenbus xenfilt xenvbd xenvif xennet xeniface xenagent XenSvc xenbus_monitor XenInstall") {
		found := false
		for _, k := range xenServices {
			if k == s {
				found = true
			}
		}
		if !found {
			t.Errorf("%s is missing from xenServices", s)
		}
	}
}

func TestWindowsFixScriptOnlyChangesServicesThatExist(t *testing.T) {
	body, _ := scripts.ReadFile("scripts/windows-fix.sh")
	for _, want := range []string{"XEN_SERVICES", "XEN_SERVICE_REG", "XEN_CLASS_REG", `hivexregedit --export`, `--merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$work/SYSTEM" "$work/xen.reg"`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("windows-fix.sh lacks %q", want)
		}
	}
}

func TestFixWindowsGuestHandsTheXenServicesToTheScript(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixWindowsGuest(context.Background(), []string{"vdc", "vdd"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.scripts[0], "XEN_SERVICES="+quote(strings.Join(xenServices, " "))) {
		t.Errorf("the services were not passed:\n%s", r.scripts[0])
	}
	if !strings.Contains(r.scripts[0], "XEN_SERVICE_REG="+quote(xenServiceRegTemplate())) || !strings.Contains(r.scripts[0], "XEN_CLASS_REG="+quote(xenClassReg())) {
		t.Error("the registry changes were not passed")
	}
}
