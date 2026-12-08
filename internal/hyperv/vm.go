package hyperv

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Disk is one hard disk of a VM.
type Disk struct {
	// Path is the file on the host, such as C:\Hyper-V\Virtual Hard Disks\web01.vhdx. Empty for a pass-through disk.
	Path string
	// Format is "vhdx" or "vhd".
	Format    string
	SizeBytes int64
	// Controller is the controller's type and number, such as "SCSI 0" or "IDE 0"; Location is the slot on it.
	Controller string
	Location   int
	// Parent is the parent disk's path when this is a differencing disk, otherwise empty.
	Parent string
	// PassThrough is a physical disk on the host.
	PassThrough bool
	// Shared is a shared VHDX (persistent reservations on).
	Shared bool
	// Boot says the VM's boot order starts with this disk.
	Boot bool
}

// NIC is one network adapter.
type NIC struct {
	// MAC is lower case with colons.
	MAC string
	// IPs are the addresses the integration services report; empty when the VM is off.
	IPs []string
}

// VM is what the host reports about one VM.
type VM struct {
	Name, ID string
	// State is Hyper-V's: Running, Off, Saved, Paused and others.
	State      string
	Generation int
	CPUs       int
	MemoryMB   int64
	Disks      []Disk
	NICs       []NIC
	// HasCheckpoints is true when the VM has any checkpoint, so its disk is a chain of differencing disks.
	HasCheckpoints bool
	// GuestOSName, GuestOSVersion and GuestOSMajor come from the KVP exchange (OSName, OSVersion, OSMajorVersion). They
	// are empty unless the VM runs with integration services.
	GuestOSName, GuestOSVersion, GuestOSMajor string
}

// Firmware is "efi" for a generation 2 VM and "bios" for generation 1; empty for any other generation.
func (v VM) Firmware() string {
	switch v.Generation {
	case 1:
		return "bios"
	case 2:
		return "efi"
	}
	return ""
}

// VMSummary is one line of the host's VM list.
type VMSummary struct {
	Name, ID, State string
	Generation      int
}

// list reads a JSON list that PowerShell 5.1 prints as a bare object when it holds one item, and as null when empty.
type list[T any] []T

func (l *list[T]) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	switch {
	case s == "null" || s == "":
		*l = nil
	case strings.HasPrefix(s, "["):
		var out []T
		if err := json.Unmarshal(b, &out); err != nil {
			return err
		}
		*l = out
	default:
		var one T
		if err := json.Unmarshal(b, &one); err != nil {
			return err
		}
		*l = []T{one}
	}
	return nil
}

type rawVM struct {
	Matches        int
	Name           string
	ID             string `json:"Id"`
	State          string
	Generation     int
	CPUs           int
	MemoryMB       int64
	HasCheckpoints bool
	Disks          list[struct {
		Path, Format     string
		Size             int64
		ControllerType   string
		ControllerNumber int
		Location         int
		Parent           string
		PassThrough      bool
		Shared, Boot     bool
	}]
	NICs list[struct {
		MAC string
		IPs list[string]
	}]
	Kvp *struct{ OSName, OSVersion, OSMajorVersion string }
}

// checkName refuses a name the host cannot hold: empty, over 100 characters, or with a control character. Every other
// name is safe, because it reaches a script only as base64.
func checkName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > 100 || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return help.Errorf("hyperv-vm-name-invalid", name)
	}
	return nil
}

// script builds a PowerShell script that finds the one VM named name ($m) and then runs body. The name is the only
// thing that varies between calls, and it is base64, whose characters cannot end a quoted string.
func script(name, body string) string {
	return named(name, "$m=@(Get-VM|Where-Object{$_.Name -eq $n});"+body)
}

// named builds a script that holds name in $n and then runs body.
func named(name, body string) string {
	b64 := base64.StdEncoding.EncodeToString([]byte(name))
	return "$ErrorActionPreference='Stop';try{$n=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('" + b64 + "'));" + body +
		"}catch{[Console]::Error.WriteLine($_.Exception.Message);exit 1}"
}

func shareScript(name string) string {
	return named(name, "$s=@(Get-SmbShare|Where-Object{$_.Name -eq $n});$p=$null;if($s.Count -eq 1){$p=[string]$s[0].Path};@{Path=$p}|ConvertTo-Json -Compress")
}

const one = "if($m.Count -ne 1){throw 'there is not exactly one VM of that name'};$v=$m[0];"

func describeScript(name string) string {
	return script(name, "if($m.Count -ne 1){@{Matches=$m.Count}|ConvertTo-Json -Compress;return};$v=$m[0];"+
		// the disk the boot order starts with: generation 2 reads the firmware, generation 1 starts from IDE 0 location 0
		"$bt='';$bn=0;$bl=0;"+
		"if($v.Generation -eq 2){$e=@((Get-VMFirmware -VM $v).BootOrder|Where-Object{$_.BootType -eq 'Drive' -and $_.Device.GetType().Name -eq 'HardDiskDrive'})|Select-Object -First 1;"+
		"if($e){$bt=[string]$e.Device.ControllerType;$bn=[int]$e.Device.ControllerNumber;$bl=[int]$e.Device.ControllerLocation}}else{$bt='IDE'};"+
		"$d=@(Get-VMHardDiskDrive -VM $v|ForEach-Object{$p=[string]$_.Path;$pt=($null -ne $_.DiskNumber);$f='';$s=0;$pa='';"+
		"if(-not $pt){$h=Get-VHD -Path $p;$f=[string]$h.VhdFormat;$s=[int64]$h.Size;$pa=[string]$h.ParentPath};"+
		"@{Path=$p;Format=$f;Size=$s;ControllerType=[string]$_.ControllerType;ControllerNumber=[int]$_.ControllerNumber;Location=[int]$_.ControllerLocation;Parent=$pa;PassThrough=$pt;"+
		"Shared=[bool]$_.SupportPersistentReservations;Boot=([string]$_.ControllerType -eq $bt -and [int]$_.ControllerNumber -eq $bn -and [int]$_.ControllerLocation -eq $bl)}});"+
		"$a=@(Get-VMNetworkAdapter -VM $v|ForEach-Object{@{MAC=[string]$_.MacAddress;IPs=@($_.IPAddresses|ForEach-Object{[string]$_})}});"+
		// the guest's operating system, which the integration services report while the VM runs
		"$k=$null;try{$c=Get-CimInstance -Namespace root\\virtualization\\v2 -ClassName Msvm_ComputerSystem -Filter ('Name=''{0}''' -f $v.Id.Guid);"+
		"foreach($i in (Get-CimAssociatedInstance -InputObject $c -ResultClassName Msvm_KvpExchangeComponent).GuestIntrinsicExchangeItems){$q=([xml]$i).INSTANCE.PROPERTY;"+
		"$nm=($q|Where-Object{$_.NAME -eq 'Name'}).VALUE;if($nm -in 'OSName','OSVersion','OSMajorVersion'){if(-not $k){$k=@{}};$k[$nm]=[string]($q|Where-Object{$_.NAME -eq 'Data'}).VALUE}}}catch{};"+
		"@{Matches=1;Name=$v.Name;Id=$v.Id.Guid;State=[string]$v.State;Generation=[int]$v.Generation;CPUs=[int](Get-VMProcessor -VM $v).Count;MemoryMB=[int64]($v.MemoryStartup/1MB);"+
		"HasCheckpoints=(@(Get-VMSnapshot -VM $v).Count -gt 0);Disks=$d;NICs=$a;Kvp=$k}|ConvertTo-Json -Depth 5 -Compress")
}

const listScript = "$ErrorActionPreference='Stop';try{$l=@(Get-VM|ForEach-Object{@{Name=$_.Name;Id=$_.Id.Guid;State=[string]$_.State;Generation=[int]$_.Generation}});" +
	"ConvertTo-Json -InputObject $l -Compress -Depth 3}catch{[Console]::Error.WriteLine($_.Exception.Message);exit 1}"

func stateScript(name string) string {
	return script(name, one+"ConvertTo-Json -InputObject ([string]$v.State) -Compress")
}

func startScript(name string) string { return script(name, one+"Start-VM -VM $v|Out-Null") }

// stopScript asks the guest to shut down through its integration services, or turns the VM off.
func stopScript(name string, graceful bool) string {
	if graceful {
		return script(name, one+"Stop-VM -VM $v -Force|Out-Null")
	}
	return script(name, one+"Stop-VM -VM $v -TurnOff -Force|Out-Null")
}

// DescribeVM reads one VM by its exact name. It is refused when the host has none or more than one of that name.
func (c *Client) DescribeVM(ctx context.Context, name string) (VM, error) {
	if err := checkName(name); err != nil {
		return VM{}, err
	}
	out, err := c.call(ctx, "describing VM", describeScript(name))
	if err != nil {
		return VM{}, err
	}
	var raw rawVM
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return VM{}, help.Errorf("hyperv-output-unreadable", "the VM description", "not the JSON the tool expects")
	}
	switch {
	case raw.Matches == 0:
		return VM{}, help.Errorf("hyperv-vm-not-found", name)
	case raw.Matches > 1:
		return VM{}, help.Errorf("hyperv-vm-ambiguous", raw.Matches, name)
	}
	vm := VM{Name: raw.Name, ID: raw.ID, State: raw.State, Generation: raw.Generation, CPUs: raw.CPUs, MemoryMB: raw.MemoryMB, HasCheckpoints: raw.HasCheckpoints}
	for _, d := range raw.Disks {
		vm.Disks = append(vm.Disks, Disk{Path: d.Path, Format: formatOf(d.Format, d.Path), SizeBytes: d.Size, Controller: fmt.Sprintf("%s %d", d.ControllerType, d.ControllerNumber),
			Location: d.Location, Parent: d.Parent, PassThrough: d.PassThrough, Shared: d.Shared, Boot: d.Boot})
	}
	for _, n := range raw.NICs {
		vm.NICs = append(vm.NICs, NIC{MAC: macOf(n.MAC), IPs: []string(n.IPs)})
	}
	if raw.Kvp != nil {
		vm.GuestOSName, vm.GuestOSVersion, vm.GuestOSMajor = raw.Kvp.OSName, raw.Kvp.OSVersion, raw.Kvp.OSMajorVersion
	}
	return vm, nil
}

// formatOf is the disk's format in lower case; from the file name when the host did not say.
func formatOf(format, path string) string {
	if f := strings.ToLower(format); f != "" {
		return f
	}
	switch strings.ToLower(path[max(0, strings.LastIndex(path, ".")):]) {
	case ".vhdx":
		return "vhdx"
	case ".vhd":
		return "vhd"
	}
	return ""
}

// macOf writes Hyper-V's 12 hexadecimal digits as lower case pairs with colons.
func macOf(s string) string {
	s = strings.ToLower(s)
	if len(s) != 12 {
		return s
	}
	var parts []string
	for i := 0; i < 12; i += 2 {
		parts = append(parts, s[i:i+2])
	}
	return strings.Join(parts, ":")
}

// ListVMs lists the VMs of the host.
func (c *Client) ListVMs(ctx context.Context) ([]VMSummary, error) {
	out, err := c.call(ctx, "listing VMs", listScript)
	if err != nil {
		return nil, err
	}
	var raw list[struct {
		Name       string
		ID         string `json:"Id"`
		State      string
		Generation int
	}]
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, help.Errorf("hyperv-output-unreadable", "the VM list", "not the JSON the tool expects")
	}
	var vms []VMSummary
	for _, r := range raw {
		vms = append(vms, VMSummary{Name: r.Name, ID: r.ID, State: r.State, Generation: r.Generation})
	}
	return vms, nil
}

// ShareRoot is the folder on the host that the SMB share called name serves. A disk is under the share when its path is
// under this folder.
func (c *Client) ShareRoot(ctx context.Context, name string) (string, error) {
	out, err := c.call(ctx, "reading the SMB share", shareScript(name))
	if err != nil {
		return "", err
	}
	var raw struct{ Path *string }
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return "", help.Errorf("hyperv-output-unreadable", "the SMB share", "not the JSON the tool expects")
	}
	if raw.Path == nil || *raw.Path == "" {
		return "", help.Errorf("hyperv-share-not-found", name)
	}
	return *raw.Path, nil
}
