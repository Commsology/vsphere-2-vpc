// Package guestrecv is the receiver that runs on a move's worker for an agent move (spec docs/specs/2026-12-04-warm-agent.md,
// 8.3): it listens for the agent's TLS streams, writes what they carry onto the target volumes, keeps a hash file for each, and
// takes its orders from the control side over a unix socket in its own folder. The control side reaches the socket through the
// worker's SSH connection with `v2v-reader ctl`.
package guestrecv

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
)

// DiskJob is one target the receiver writes, in plan order.
type DiskJob struct {
	Device string `json:"device"`
	// SkipZeros is for a blank data volume (guestlink.Target.SkipZeros).
	SkipZeros bool `json:"skipZeros,omitempty"`
	// Size is how many bytes of the device hold the disk, which a rehash reads; zero means the whole device.
	Size uint64 `json:"size,omitempty"`
}

// Job is what the receiver is started with. It holds no secret: the receiver makes its own certificate and key in memory.
type Job struct {
	MoveID string    `json:"moveId"`
	Disks  []DiskJob `json:"disks"`
	// Addr is where to listen, for example ":9443".
	Addr string `json:"addr"`
	// Dir holds the control socket and the hash files; owner only.
	Dir string `json:"dir"`
	// Rehash is for a worker that replaced a lost one: the volumes hold what the lost worker confirmed but its hash files are
	// gone, so each volume is read to its size and every block hashed before any agent is admitted (spec 11).
	Rehash bool `json:"rehash,omitempty"`
}

// Info is what the control side needs to build the agent's file: the certificate fingerprint the agent pins and the address
// the receiver listens on.
type Info struct {
	Fingerprint string `json:"fingerprint"`
	Addr        string `json:"addr"`
}

// DefaultDir is the receiver's folder on a worker: one move has one worker, so there is one receiver.
const DefaultDir = "/var/lib/v2v-receiver"

const socketName = "receiver.sock"

func newCert() (tls.Certificate, string, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	tpl := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "v2v-receiver"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(7 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, guestlink.Fingerprint(der), nil
}

// Run opens the devices, listens for the agent and answers the control socket until Stop is asked or ctx ends. It returns
// nil after a stop, once every device and hash file is flushed and closed.
func Run(ctx context.Context, job Job) error {
	if job.MoveID == "" || len(job.Disks) == 0 || job.Dir == "" {
		return errors.New("the receiver needs a move, disks and a folder")
	}
	if err := os.MkdirAll(job.Dir, 0o700); err != nil {
		return err
	}
	var closers []func() error
	defer func() {
		for _, c := range closers {
			_ = c()
		}
	}()
	targets := make([]guestlink.Target, len(job.Disks))
	devices := make([]*os.File, len(job.Disks))
	hashFiles := make([]*guestlink.HashFile, len(job.Disks))
	for i, d := range job.Disks {
		mode := os.O_WRONLY
		if job.Rehash {
			mode = os.O_RDWR // the volume is read for its hashes; the receiver still writes only what the agent sends
		}
		dev, err := os.OpenFile(d.Device, mode, 0)
		if err != nil {
			return fmt.Errorf("cannot open %s for writing: %w", d.Device, err)
		}
		closers = append(closers, dev.Close)
		if d.SkipZeros && !job.Rehash {
			// a blank volume is not blank: the ends are where a stale partition table header is read, and a zero range over a
			// block this receiver never wrote is skipped (D284), so they are zeroed before any frame arrives (D315)
			size, err := dev.Seek(0, io.SeekEnd)
			if err != nil {
				return fmt.Errorf("cannot read the size of %s: %w", d.Device, err)
			}
			if err := guestlink.ClearEnds(dev, size); err != nil {
				return fmt.Errorf("cannot clear the ends of %s: %w", d.Device, err)
			}
		}
		path := filepath.Join(job.Dir, "disk"+strconv.Itoa(i)+".hashes")
		if job.Rehash {
			_ = os.Remove(path) // what an earlier receiver kept is not believed
		}
		h, err := guestlink.OpenHashFile(path)
		if err != nil {
			return err
		}
		closers = append(closers, h.Close)
		targets[i] = guestlink.Target{Dev: dev, Hashes: h, SkipZeros: d.SkipZeros}
		devices[i], hashFiles[i] = dev, h
	}
	cert, fp, err := newCert()
	if err != nil {
		return err
	}
	var mu sync.Mutex
	allowed := ""
	ln, err := tls.Listen("tcp", job.Addr, guestlink.ServerTLSAllow(cert, func() string { mu.Lock(); defer mu.Unlock(); return allowed }))
	if err != nil {
		return err
	}
	hub := guestlink.NewHub(job.MoveID, guestlink.NewReceiver(targets))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { _ = hub.Serve(ctx, ln) }()

	sock := filepath.Join(job.Dir, socketName)
	_ = os.Remove(sock)
	cl, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	stopped := make(chan struct{})
	var stopOnce sync.Once
	// hashed is closed once the hashes are ready: at once, or after each volume has been read when Rehash is set
	hashed := make(chan struct{})
	var rehashErr error
	if job.Rehash {
		go func() {
			defer close(hashed)
			for i, d := range job.Disks {
				f := devices[i]
				size := d.Size
				if size == 0 {
					end, err := f.Seek(0, io.SeekEnd)
					if err != nil {
						rehashErr = err
						return
					}
					size = uint64(end)
				}
				if err := hashFiles[i].Rebuild(f, size); err != nil {
					rehashErr = fmt.Errorf("disk %d: %w", i, err)
					return
				}
			}
		}()
	} else {
		close(hashed)
	}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any, err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, r *http.Request) {
		reply(w, Info{Fingerprint: fp, Addr: ln.Addr().String()}, nil)
	})
	mux.HandleFunc("POST /allow", func(w http.ResponseWriter, r *http.Request) {
		// no agent is admitted before the hashes are there: a compare would find every block different
		select {
		case <-hashed:
			if rehashErr != nil {
				http.Error(w, "the hashes of the volumes could not be rebuilt: "+rehashErr.Error(), http.StatusConflict)
				return
			}
		case <-r.Context().Done():
			return
		}
		var in struct {
			Fingerprint string `json:"fingerprint"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Fingerprint == "" {
			http.Error(w, "a fingerprint is needed", http.StatusBadRequest)
			return
		}
		mu.Lock()
		allowed = in.Fingerprint
		mu.Unlock()
		reply(w, struct{}{}, nil)
	})
	mux.HandleFunc("GET /wait", func(w http.ResponseWriter, r *http.Request) {
		ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
		err := hub.WaitConnected(r.Context(), time.Duration(ms)*time.Millisecond)
		if err != nil {
			http.Error(w, err.Error(), http.StatusGatewayTimeout)
			return
		}
		reply(w, struct{}{}, nil)
	})
	mux.HandleFunc("POST /start", func(w http.ResponseWriter, r *http.Request) {
		var cmd guestlink.Command
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			http.Error(w, "the command is not JSON", http.StatusBadRequest)
			return
		}
		reply(w, struct{}{}, hub.Start(cmd))
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		st := hub.Status()
		reply(w, statusJSON{Running: st.Running, Error: st.Error, Report: st.Report}, nil)
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		// what lies after each disk is zeroed before the volumes are flushed and the conversion reads them (D314)
		floors := make([]uint64, len(job.Disks))
		sizes := make([]int64, len(job.Disks))
		for i, d := range job.Disks {
			end, err := devices[i].Seek(0, io.SeekEnd)
			if err != nil {
				http.Error(w, "the size of "+d.Device+" cannot be read: "+err.Error(), http.StatusInternalServerError)
				return
			}
			floors[i], sizes[i] = d.Size, end
		}
		cleared, err := hub.ClearTails(floors, sizes)
		if err != nil {
			http.Error(w, "what lies after the disks was not cleared: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if err := hub.Flush(); err != nil {
			http.Error(w, "the devices were not flushed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		reply(w, StopResult{Cleared: cleared}, nil)
		stopOnce.Do(func() { close(stopped) })
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(cl) }()
	defer func() {
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = srv.Shutdown(sc)
		_ = os.Remove(sock)
	}()
	select {
	case <-stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StopResult is the receiver's answer to a stop: the bytes it zeroed after each disk, in plan order.
type StopResult struct {
	Cleared []uint64 `json:"cleared"`
}

type statusJSON struct {
	Running bool             `json:"running"`
	Error   string           `json:"error,omitempty"`
	Report  guestlink.Report `json:"report"`
}
