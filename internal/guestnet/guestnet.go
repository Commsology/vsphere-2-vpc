// Package guestnet decides how to change a Linux guest's network settings that name the source server's MAC
// address, so that the guest's network comes up on the new server's card. It does no input or output: the
// worker reads the guest's files, this package returns the files to write, and the worker writes them.
//
// The new server's MAC address does not exist yet when the files are changed, so a setting is never changed to
// name it. The card keeps the name the old card had (a udev rule), and settings that named the old MAC address
// name the card by that name. When cloud-init will set up the network at first boot, the old card's own settings
// are removed instead, so two definitions never fight over one card, and no rule is written: cloud-init names the
// card.
package guestnet

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// RenameRulePath is the udev rule that gives the new server's virtio card the name the old card had.
const RenameRulePath = "/etc/udev/rules.d/70-v2v-net.rules"

// BackupDir is where, in the guest, the originals of every changed or removed file are kept.
const BackupDir = "/var/lib/v2v/net-backup"

// File is a file in the guest.
type File struct {
	Path string // absolute in the guest
	Mode int64
	Data []byte
}

// MACRef is a MAC address string the worker found in a file under /etc.
type MACRef struct{ Path, MAC string }

// Guest is what the worker read from the guest.
type Guest struct {
	Files              []File
	Refs               []MACRef
	CloudInitInstalled bool
	// Links are the paths in CloudInitProbes that are symbolic links in the guest, and Masked the paths in
	// CloudInitMaskPaths that are links to /dev/null. Both are read before the worker deletes the links in its copy
	// of /etc.
	Links  []string
	Masked []string
}

// Input names the source's MAC addresses. With OldMACs empty (a Veeam move, which does not report them) every
// MAC address a binding names is old, and Carried is found from the guest's netplan, ifcfg and keyfile settings,
// never from udev rules.
type Input struct {
	OldMACs []string
	Carried string
}

// Result is what to do to the guest. Backup holds each changed or removed file's original at BackupDir + Path.
type Result struct {
	Write  []File
	Backup []File
	Remove []string
	Notes  []help.Message
}

const (
	kindOther = iota
	kindNetplan
	kindIfcfg
	kindKeyfile
	kindUdev
)

const persistentNetRules = "/etc/udev/rules.d/70-persistent-net.rules"

func kindOf(p string) int {
	dir, base := path.Dir(p), path.Base(p)
	switch {
	case dir == "/etc/netplan" && strings.HasSuffix(base, ".yaml"):
		return kindNetplan
	case (dir == "/etc/sysconfig/network-scripts" || dir == "/etc/sysconfig/network") && strings.HasPrefix(base, "ifcfg-"):
		return kindIfcfg
	case dir == "/etc/NetworkManager/system-connections" && strings.HasSuffix(base, ".nmconnection"):
		return kindKeyfile
	case dir == "/etc/udev/rules.d" && strings.HasSuffix(base, ".rules"):
		return kindUdev
	}
	return kindOther
}

// binding is a place where the guest's settings tie a card to a MAC address.
type binding struct {
	kind int
	path string
	mac  string
	name string // the name the card has, when the file says
}

// edit is what one file's rules did to it.
type edit struct {
	data        []byte
	changed     bool
	remove      bool
	carriedCard bool // the file held the carried card's definition and it was changed or removed
	unreadable  bool
	memberKept  []string // netplan: carried cards kept because a bridge, bond, VRF or VLAN names them
	macSet      bool     // netplan: a setting that forces a MAC address was removed
}

func normMAC(s string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(s), `"'`))
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`)

// Rewrite decides the changes. See the rules in the plan: carried MAC, old name, cloud-init, the carried card's
// definitions, MAC-setting lines, the rename rule, notes, backups.
func Rewrite(g Guest, in Input) Result {
	files := append([]File(nil), g.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	binds := bindings(files)
	carried := normMAC(in.Carried)
	every := len(in.OldMACs) == 0
	var unknown help.Message
	unknownSet := false
	// On a Veeam move the carried card is found from netplan, ifcfg and keyfile settings only: a udev
	// persistent-net entry often belongs to a card replaced long ago. Udev entries still give the old name below.
	if every && carried == "" {
		seen := distinct(binds, kindUdev)
		if len(seen) > 1 {
			unknown = help.New("note-mac-carried-unknown", strings.Join(seen, ", "))
			unknownSet = true
		}
		if len(seen) == 1 {
			carried = seen[0]
		}
	}
	old := map[string]bool{carried: carried != ""}
	for _, m := range in.OldMACs {
		old[normMAC(m)] = true
	}
	isOld := func(mac string) bool { return every || old[mac] }

	var names []string
	for _, b := range binds {
		if carried != "" && b.mac == carried && nameRE.MatchString(b.name) && !contains(names, b.name) {
			names = append(names, b.name)
		}
	}
	oldName := ""
	if len(names) > 0 {
		oldName = names[0]
	}

	live := cloudInitLive(g)
	members := netplanMembers(files)

	var res Result
	changed, keptFiles := map[string]bool{}, map[string]bool{}
	var carriedFiles, unreadable, macSetFiles []string
	var memberNotes []help.Message
	for _, f := range files {
		var e edit
		switch kindOf(f.Path) {
		case kindNetplan:
			e = editNetplan(f, carried, oldName, live, members)
		case kindIfcfg:
			e = editIfcfg(f, carried, live)
		case kindKeyfile:
			e = editKeyfile(f, carried, oldName, live)
		}
		if e.unreadable {
			unreadable = append(unreadable, f.Path)
		}
		for _, id := range e.memberKept {
			keptFiles[f.Path] = true
			how := "it was left as it is"
			if oldName != "" {
				how = "it now matches the name " + oldName
			}
			memberNotes = append(memberNotes, help.New("note-mac-netplan-member", id, f.Path, how))
		}
		if !e.changed && !e.remove {
			continue
		}
		changed[f.Path] = true
		res.Backup = append(res.Backup, File{Path: BackupDir + f.Path, Mode: f.Mode, Data: f.Data})
		if e.remove {
			res.Remove = append(res.Remove, f.Path)
		} else {
			res.Write = append(res.Write, File{Path: f.Path, Mode: f.Mode, Data: e.data})
		}
		if e.carriedCard {
			carriedFiles = append(carriedFiles, f.Path)
		} else if !e.remove && (len(e.memberKept) == 0 || e.macSet) {
			macSetFiles = append(macSetFiles, f.Path)
		}
	}

	// When cloud-init sets up the network it names the card itself, as on every earlier move of a cloud-init guest.
	ruleWritten := false
	if oldName != "" && !live {
		if rule, backup := renameRule(files, oldName); rule != nil {
			res.Write = append(res.Write, *rule)
			if backup != nil {
				res.Backup = append(res.Backup, *backup)
			}
			ruleWritten = true
			changed[RenameRulePath] = true
		}
	}
	sort.Slice(res.Write, func(i, j int) bool { return res.Write[i].Path < res.Write[j].Path })
	sort.Slice(res.Backup, func(i, j int) bool { return res.Backup[i].Path < res.Backup[j].Path })

	if unknownSet {
		res.Notes = append(res.Notes, unknown)
	}
	switch {
	case live && len(carriedFiles) > 0:
		res.Notes = append(res.Notes, help.New("note-mac-cloud-init", strings.Join(carriedFiles, ", "), BackupDir))
	case !live && (len(carriedFiles) > 0 || ruleWritten):
		target := oldName
		if target == "" {
			target = "by its driver (virtio_net)"
		}
		touched := append([]string(nil), carriedFiles...)
		if ruleWritten {
			touched = append(touched, RenameRulePath)
		}
		res.Notes = append(res.Notes, help.New("note-mac-rebound", carried, strings.Join(touched, ", "), target, BackupDir))
	}
	res.Notes = append(res.Notes, memberNotes...)
	if len(macSetFiles) > 0 {
		res.Notes = append(res.Notes, help.New("note-mac-set-removed", strings.Join(macSetFiles, ", "), BackupDir))
	}
	if len(names) > 1 {
		res.Notes = append(res.Notes, help.New("note-mac-names-differ", strings.Join(names, ", "), oldName))
	}
	left := map[string]bool{}
	if carried != "" {
		for _, b := range binds {
			if b.kind != kindUdev && b.mac != carried {
				left[b.path] = true
			}
		}
	}
	if len(left) > 0 {
		res.Notes = append(res.Notes, help.New("note-nics-left", strings.Join(sortedKeys(left), ", ")))
	}
	for _, p := range unreadable {
		res.Notes = append(res.Notes, help.New("note-netplan-unreadable", p))
	}
	others := map[string]bool{}
	for _, r := range g.Refs {
		if isOld(normMAC(r.MAC)) && !changed[r.Path] && !left[r.Path] && !keptFiles[r.Path] && r.Path != persistentNetRules && r.Path != RenameRulePath {
			others[r.Path] = true
		}
	}
	if len(others) > 0 {
		res.Notes = append(res.Notes, help.New("note-mac-other-files", strings.Join(sortedKeys(others), ", ")))
	}
	return res
}

// renameRule is the udev rule that gives the new server's virtio card the name, and the original of the rule file when
// the guest has a different one. Both are nil when the guest's rule is already right.
func renameRule(files []File, name string) (rule, backup *File) {
	data := []byte(`SUBSYSTEM=="net", ACTION=="add", DRIVERS=="virtio_net", NAME="` + name + "\"\n")
	for _, f := range files {
		if f.Path != RenameRulePath {
			continue
		}
		if string(f.Data) == string(data) {
			return nil, nil
		}
		backup = &File{Path: BackupDir + RenameRulePath, Mode: f.Mode, Data: f.Data}
	}
	return &File{Path: RenameRulePath, Mode: 0o644, Data: data}, backup
}

// bindings lists, in the order the old name is looked for (udev, netplan, ifcfg, keyfile, each by path), every
// place the guest's settings tie a card to a MAC address.
func bindings(files []File) []binding {
	var out []binding
	for _, kind := range []int{kindUdev, kindNetplan, kindIfcfg, kindKeyfile} {
		for _, f := range files {
			if kindOf(f.Path) != kind {
				continue
			}
			switch kind {
			case kindUdev:
				out = append(out, udevBindings(f)...)
			case kindNetplan:
				out = append(out, netplanBindings(f)...)
			case kindIfcfg:
				out = append(out, ifcfgBindings(f)...)
			case kindKeyfile:
				out = append(out, keyfileBindings(f)...)
			}
		}
	}
	return out
}

// distinct lists the MAC addresses the bindings name, leaving out bindings of the kind skip.
func distinct(binds []binding, skip int) []string {
	set := map[string]bool{}
	for _, b := range binds {
		if b.kind != skip {
			set[b.mac] = true
		}
	}
	return sortedKeys(set)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
