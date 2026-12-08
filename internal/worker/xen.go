package worker

import "strings"

// A Classic Windows server carries Xen PV drivers. virt-v2v leaves them in the converted copy, and on VPC the first boot
// stops with 0x0000DEAD ("What failed: xen.sys"). Switching them off in the converted copy lets it boot (S-515 W1, tested
// on a shadow copy of a Windows Server 2022 Classic server). The change is made to the copy's SYSTEM hive only; the source
// is never touched (spec docs/specs/2026-12-04-warm-agent.md section 7.3, D274).

// xenServices are the services the spike switched off.
var xenServices = []string{"xenbus", "xenfilt", "xenvbd", "xenvif", "xennet", "xeniface", "xenagent", "XenSvc", "xenbus_monitor", "XenInstall"}

// xenClasses are the device setup classes where XENFILT is an upper filter: IDE controllers (HDC) and System.
var xenClasses = []string{"{4d36e96a-e325-11ce-bfc1-08002be10318}", "{4d36e97d-e325-11ce-bfc1-08002be10318}"}

// xenServiceRegTemplate is the .reg text for one service, with @NAME@ for its name. windows-fix.sh fills it in only for
// services that exist in the guest: merging a key for a service that is not there would make a stray one.
func xenServiceRegTemplate() string {
	return strings.Join([]string{
		"Windows Registry Editor Version 5.00",
		"",
		`[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\@NAME@]`,
		`"Start"=dword:00000004`,
		"",
	}, "\n")
}

// xenClassReg deletes the UpperFilters value of both classes. The script merges it only when the guest has Xen drivers.
func xenClassReg() string {
	lines := []string{"Windows Registry Editor Version 5.00", ""}
	for _, c := range xenClasses {
		lines = append(lines, `[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Control\Class\`+c+`]`, `"UpperFilters"=-`, "")
	}
	return strings.Join(lines, "\n")
}

// xenReg is the whole change for the given services that exist in the guest: each one's Start set to 4 (disabled) and
// the UpperFilters of both classes deleted. It is empty for a guest with no Xen drivers. windows-fix.sh does the same
// with the same two texts.
func xenReg(existing []string) string {
	if len(existing) == 0 {
		return ""
	}
	var b strings.Builder
	for _, name := range existing {
		b.WriteString(strings.ReplaceAll(xenServiceRegTemplate(), "@NAME@", name))
		b.WriteString("\n")
	}
	b.WriteString(xenClassReg())
	return b.String()
}
