package guestpush

// What the customer types when the tool does not push the agent. The Windows lines are what the Windows agent answers to
// (`v2v-guest.exe install` and `uninstall`, which refuse to run outside an administrator prompt).
const (
	CustomerInstallLinux     = "sudo ./v2v-guest install"
	CustomerInstallWindows   = "v2v-guest.exe install (in an administrator prompt)"
	CustomerUninstallLinux   = "sudo v2v-guest uninstall"
	CustomerUninstallWindows = "v2v-guest.exe uninstall (in an administrator prompt)"
)
