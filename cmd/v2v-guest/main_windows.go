//go:build windows

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"golang.org/x/sys/windows/svc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestagent"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcopy"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestcutover"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestwin"
)

func install() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	s, file, err := readOwnFile(self)
	if err != nil {
		return err
	}
	l, err := guestwin.Install(guestwin.SystemOptions(file))
	if err != nil {
		return err
	}
	fmt.Printf("installed for %s:\n", s)
	for _, o := range l.Objects {
		fmt.Printf("  %s %s\n", o.Kind, o.Path)
	}
	return nil
}

func uninstall() error {
	removed, err := guestwin.Uninstall(guestwin.SystemOptions(nil))
	for _, o := range removed {
		if o.AfterExit {
			fmt.Printf("removed %s %s (Windows deletes it at the next restart)\n", o.Kind, o.Path)
			continue
		}
		fmt.Printf("removed %s %s\n", o.Kind, o.Path)
	}
	return err
}

// serve runs as the Windows service when the service manager started it, and in the console otherwise.
func serve() error {
	inService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	if !inService {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return serveTracked(ctx)
	}
	if log, err := guestwin.OpenLog(); err == nil {
		defer log.Close()
		os.Stderr = log
	}
	return svc.Run(guestwin.ServiceName, service{})
}

type service struct{}

func (service) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveTracked(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case r := <-requests:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			}
		case err := <-done:
			if err != nil {
				fmt.Fprintln(os.Stderr, "v2v-guest:", err)
				return true, 1
			}
			return false, 0
		}
	}
}

// serveTracked starts the disk write tracker, then serves the worker until ctx ends. The tracker's session belongs to
// the system, so it keeps recording if this process dies. At a stop the agent saves its stamps and the USN journal
// positions.
func serveTracked(ctx context.Context) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	s, _, err := readOwnFile(self)
	if err != nil {
		return err
	}
	cert, err := tls.X509KeyPair([]byte(s.ClientCertPEM), []byte(s.ClientKeyPEM))
	if err != nil {
		return errors.New("the move's agent certificate is unusable: " + err.Error())
	}
	tr, err := openTracker()
	if err != nil {
		return err
	}
	go maintain(ctx, tr)
	link(ctx, s, cert)
	cps, err := guestwin.Checkpoints()
	if err != nil {
		fmt.Fprintln(os.Stderr, "v2v-guest: the USN journal positions were not saved, so the next start compares whole volumes:", err)
		cps = nil
	}
	return tr.Close(cps)
}

// maintain keeps the tracker's files small and its stamps current between passes, until ctx ends.
func maintain(ctx context.Context, tr *guestwin.Tracker) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := tr.Maintain(); err != nil {
				fmt.Fprintln(os.Stderr, "v2v-guest: the disk write tracker could not be maintained, will retry:", err)
			}
		}
	}
}

func openTracker() (*guestwin.Tracker, error) {
	if err := guestwin.EnsureJournals(guestwin.SystemOptions(nil)); err != nil {
		return nil, err
	}
	cfg, err := guestwin.SystemConfig()
	if err != nil {
		return nil, err
	}
	tr, err := guestwin.Open(cfg)
	if err != nil {
		return nil, err
	}
	if tr.Restarted() {
		looks, err := guestwin.FirstLooks(tr.Checkpoints())
		if err != nil {
			fmt.Fprintln(os.Stderr, "v2v-guest: no USN first look, the whole disk will be compared:", err)
		}
		for _, f := range looks {
			if f.Whole {
				fmt.Fprintf(os.Stderr, "v2v-guest: %s: %s (the whole disk is compared)\n", f.Volume, f.Reason)
				continue
			}
			fmt.Fprintf(os.Stderr, "v2v-guest: %s: the USN journal names %d files changed while the agent was away (a first look only; the whole disk is compared)\n", f.Volume, len(f.Files))
		}
	}
	return tr, nil
}

// agentConfig is the Windows agent's view of the system. It holds the link and no copy yet: the shadow copy reads are a later
// task (#529), so every copy command ends with an error that says so, and a stop is refused before anything is held.
func agentConfig(s guestlink.Settings, cert tls.Certificate) guestagent.Config {
	return guestagent.Config{Settings: s, Cert: cert,
		Disks:  func() ([]guestcopy.Disk, error) { return nil, errors.New("the Windows agent does not copy disks yet") },
		Mapper: guestcopy.Fsmap{},
		NewCutover: func(final guestcutover.Final, allow []string) (*guestcutover.Cutover, error) {
			return guestcutover.New(guestcutover.Config{Final: final, Allow: allow}), nil
		}}
}
