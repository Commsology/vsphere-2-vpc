// Command v2v-agent runs on a bare metal server that the worker is copying a guest onto (spec 3.1, D118). It serves
// each named drive as a network block device on a Unix socket, and the worker reaches each socket through an SSH
// port forward (`ssh -L <local port>:<socket path>`). The agent opens no network port.
//
//	v2v-agent prepare DRIVE...                      zero the first and last MiB of each drive
//	v2v-agent discard DRIVE=SOURCEBYTES...          discard each drive from its source size to its last MiB
//	v2v-agent serve --boot DRIVE=SOCKET [--data DRIVE=SOCKET]...
//	v2v-agent serve --ro DRIVE=SOCKET...            serve each drive read-only (a Classic server in rescue)
//	v2v-agent image DIR OUT                         pack the tree at DIR into an initramfs at OUT
//	v2v-agent kexec-load KERNEL INITRD MARKER       load KERNEL and INITRD to run the tool's environment
//	v2v-agent kexec-exec                            start what kexec-load loaded, at once
//
// image, kexec-load and kexec-exec start the tool's own environment on a server whose stock image cannot free its boot
// drive by moving to RAM (spec 3.5, D141 to D147; internal/ramenv). kexec-load reads the stock command line from
// /proc/cmdline.
//
// It holds no secret. Each SOCKET is an absolute path that must not exist, in a directory owned by root with mode
// 0700 (for example /run/v2v-agent); the socket is created 0600 and only a peer running as root is served, so the
// agent must run as root. SIGUSR1 lets writes reach the boot drive's first MiB (the
// worker sends it when conversion starts); SIGTERM or SIGINT stops it cleanly.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nbdagent"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ramenv"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "v2v-agent:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: v2v-agent prepare DRIVE... | discard DRIVE=SOURCEBYTES... | serve --boot DRIVE=SOCKET [--data DRIVE=SOCKET]... | serve --ro DRIVE=SOCKET... | image DIR OUT | kexec-load KERNEL INITRD MARKER | kexec-exec")
	}
	switch args[0] {
	case "prepare":
		return nbdagent.Prepare(args[1:])
	case "discard":
		return nbdagent.DiscardPast(args[1:])
	case "serve":
		drives, err := parseServe(args[1:])
		if err != nil {
			return err
		}
		return serve(drives)
	case "image":
		return image(args[1:])
	case "kexec-load":
		if len(args) != 4 || !ramenv.ValidMarker(args[3]) {
			return errors.New("usage: v2v-agent kexec-load KERNEL INITRD MARKER (MARKER is lower-case hex)")
		}
		stock, err := os.ReadFile("/proc/cmdline")
		if err != nil {
			return err
		}
		line := ramenv.Cmdline(string(stock), args[3])
		if err := ramenv.Load(args[1], args[2], line); err != nil {
			return err
		}
		fmt.Println("kexec-loaded " + line)
		return nil
	case "kexec-exec":
		if len(args) != 1 {
			return errors.New("usage: v2v-agent kexec-exec")
		}
		return ramenv.Exec()
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// parseServe reads --boot and --data flags, each DRIVE=SOCKET. The agent checks the socket path and its directory.
func parseServe(args []string) ([]nbdagent.Drive, error) {
	var drives []nbdagent.Drive
	boots := 0
	for i := 0; i < len(args); i += 2 {
		flag := args[i]
		if flag != "--boot" && flag != "--data" && flag != "--ro" {
			return nil, fmt.Errorf("unknown argument %q", flag)
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("%s needs DRIVE=SOCKET", flag)
		}
		path, sock, ok := strings.Cut(args[i+1], "=")
		if !ok || path == "" || sock == "" {
			return nil, fmt.Errorf("%s %q is not DRIVE=SOCKET", flag, args[i+1])
		}
		if flag == "--boot" {
			boots++
		}
		drives = append(drives, nbdagent.Drive{Path: path, Socket: sock, Name: filepath.Base(path), Boot: flag == "--boot", ReadOnly: flag == "--ro"})
	}
	if len(drives) == 0 {
		return nil, errors.New("no drive to serve")
	}
	if boots > 1 {
		return nil, errors.New("only one boot drive")
	}
	return drives, nil
}

// image writes the initramfs to a new file beside OUT and renames it, so OUT is either whole or absent. OUT must be
// outside DIR, or the archive would try to hold itself.
func image(args []string) error {
	if len(args) != 2 || !filepath.IsAbs(args[1]) {
		return errors.New("usage: v2v-agent image DIR OUT (OUT an absolute path outside DIR)")
	}
	dir, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	out := filepath.Clean(args[1])
	if rel, err := filepath.Rel(dir, out); err != nil || !strings.HasPrefix(rel, "..") {
		return fmt.Errorf("%s is inside %s", out, dir)
	}
	f, err := os.OpenFile(out+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := ramenv.WriteImage(f, dir); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), out)
}

func serve(drives []nbdagent.Drive) error {
	a, err := nbdagent.New(drives)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	go func() {
		for {
			select {
			case <-usr1:
				a.Unlock()
				fmt.Fprintln(os.Stderr, "v2v-agent: boot drive unlocked")
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		for i, addr := range a.Addrs() {
			fmt.Fprintf(os.Stderr, "v2v-agent: serving %s on %s\n", drives[i].Name, addr)
		}
	}()
	return a.Serve(ctx)
}
