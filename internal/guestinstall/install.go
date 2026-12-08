// Package guestinstall installs and removes the in-guest agent on Linux (spec 8.2). Install records every object it
// makes in a ledger inside the data folder; uninstall removes exactly what the ledger lists, so later steps that add
// objects (pinned BPF programs, a firewall fence) record them here and are removed with the rest (D267).
package guestinstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// Paths on the guest, below Options.Root.
const (
	BinaryPath = "/usr/local/bin/v2v-guest"
	DataDir    = "/var/lib/v2v-guest"
	UnitPath   = "/etc/systemd/system/v2v-guest.service"
	unitName   = "v2v-guest.service"
	ledgerName = "ledger.json"
)

const unit = `[Unit]
Description=Move agent
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=` + BinaryPath + ` run
Restart=always
RestartSec=2
IOSchedulingClass=idle

[Install]
WantedBy=multi-user.target
`

// Options say where to install and how to reach the system. Tests set Root to a temporary folder and replace Systemctl.
type Options struct {
	Root      string
	Binary    []byte // the per-move file (binary plus settings), installed as the service's program
	Systemctl func(args ...string) error
	IsRoot    func() bool
}

// Object is one thing install made. Kind "file" is a file, "dir" a folder removed with everything in it.
type Object struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}

// Ledger lists what install made.
type Ledger struct {
	Objects []Object `json:"objects"`
}

func (o Options) path(p string) string { return filepath.Join(o.Root, p) }

// Install writes the program, the data folder and the service and starts it. It needs root and changes nothing without it.
// Run again over an installed agent, as for a move whose worker was replaced and so has a new per-move file, it writes the new
// program, keeps every object the ledger already holds (the tracker's pins among them) and restarts the service, which
// `enable --now` would leave running with the old file.
func Install(o Options) (Ledger, error) {
	if !o.IsRoot() {
		return Ledger{}, errors.New("the agent installs as root: run it with sudo")
	}
	l, err := load(o)
	if err != nil {
		return Ledger{}, err
	}
	again := len(l.Objects) > 0
	add := func(obj Object) {
		if !slices.Contains(l.Objects, obj) {
			l.Objects = append(l.Objects, obj)
		}
	}
	dir := o.path(DataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return l, err
	}
	add(Object{"dir", dir})
	bin := o.path(BinaryPath)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return l, err
	}
	if err := writeOwnerOnly(bin, o.Binary, 0o700); err != nil {
		return l, err
	}
	add(Object{"file", bin})
	u := o.path(UnitPath)
	if err := os.MkdirAll(filepath.Dir(u), 0o755); err != nil {
		return l, err
	}
	if err := writeOwnerOnly(u, []byte(unit), 0o644); err != nil {
		return l, err
	}
	add(Object{"file", u})
	if err := save(o, l); err != nil {
		return l, err
	}
	if err := o.Systemctl("daemon-reload"); err != nil {
		return l, err
	}
	if err := o.Systemctl("enable", "--now", unitName); err != nil {
		return l, err
	}
	if again {
		return l, o.Systemctl("restart", unitName)
	}
	return l, nil
}

// Record adds an object to the ledger so uninstall removes it.
func Record(o Options, obj Object) error {
	l, err := load(o)
	if err != nil {
		return err
	}
	l.Objects = append(l.Objects, obj)
	return save(o, l)
}

// Uninstall stops the service and removes every object in the ledger, last made first, and returns what it removed. With
// no ledger (already uninstalled) it does nothing.
func Uninstall(o Options) ([]Object, error) {
	if !o.IsRoot() {
		return nil, errors.New("the agent uninstalls as root: run it with sudo")
	}
	l, err := load(o)
	if err != nil {
		return nil, err
	}
	if len(l.Objects) == 0 {
		return nil, nil
	}
	_ = o.Systemctl("disable", "--now", unitName) // a service that is already gone is fine
	var removed []Object
	for _, obj := range slices.Backward(l.Objects) {
		var err error
		switch obj.Kind {
		case "dir":
			err = os.RemoveAll(obj.Path)
		case "file":
			err = os.Remove(obj.Path)
		default:
			err = fmt.Errorf("unknown object kind %q", obj.Kind)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed = append(removed, obj)
	}
	return removed, o.Systemctl("daemon-reload")
}

func writeOwnerOnly(path string, data []byte, mode os.FileMode) error {
	_ = os.Remove(path)
	return os.WriteFile(path, data, mode)
}

func ledgerPath(o Options) string { return filepath.Join(o.path(DataDir), ledgerName) }

func save(o Options, l Ledger) error {
	b, _ := json.Marshal(l)
	return os.WriteFile(ledgerPath(o), b, 0o600)
}

func load(o Options) (Ledger, error) {
	var l Ledger
	b, err := os.ReadFile(ledgerPath(o))
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(b, &l)
}
