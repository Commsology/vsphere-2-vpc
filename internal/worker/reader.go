package worker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
)

// TicketHandler serves NFC tickets to the reader on the worker, which reaches it through an SSH
// remote port forward. The wire format is described in package reader. Each GET with the right
// bearer token mints one new ticket from src; a wrong or missing token gets 401 and mints nothing.
// minTokenLen is 32 hex characters: 128 bits from crypto/rand.
const minTokenLen = 32

func TicketHandler(src nfc.TicketSource, token string) http.Handler {
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A token shorter than minTokenLen is a caller's mistake; refuse every request rather than
		// accept a guessable or empty one.
		if len(token) < minTokenLen {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		t, err := src.Ticket(r.Context())
		if err != nil {
			http.Error(w, "no ticket", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(t)
	})
}

const readerDir = "/var/lib/v2v-reader"

// ReaderStatusPath is where the reader for a device writes its status on the worker. It depends
// only on the device, so a new Session, even in a new process, finds it. device is "vdb" or "/dev/vdb".
func ReaderStatusPath(device string) string {
	return readerDir + "/" + path.Base(device) + ".status.json"
}

func readerLogPath(device string) string {
	return readerDir + "/" + path.Base(device) + ".log"
}

// StartReader starts v2v-reader in the background on the worker. The Job goes to the reader on
// stdin, so the ticket token is in no command line and no file. Any earlier v2v-reader that still has the
// device open is killed first; if one is still there after 30 s the start fails, so two readers never write
// one device. j.StatusFile must be
// ReaderStatusPath(j.Device), or empty, which means that path.
func (s *Session) StartReader(ctx context.Context, j reader.Job) error {
	want := ReaderStatusPath(j.Device)
	if j.StatusFile == "" {
		j.StatusFile = want
	}
	if j.StatusFile != want {
		return fmt.Errorf("the reader's status file for %s must be %s so the status can be found again, not %s", j.Device, want, j.StatusFile)
	}
	body, err := scripts.ReadFile("scripts/reader-start.sh")
	if err != nil {
		return err
	}
	job, err := json.Marshal(j)
	if err != nil {
		return err
	}
	env := envHeader(map[string]string{"STATUS_FILE": j.StatusFile, "LOG_FILE": readerLogPath(j.Device), "DEVICE": j.Device})
	if _, err := s.R.RunInput(ctx, env+string(body), strings.NewReader(string(job))); err != nil {
		return fmt.Errorf("could not start the reader for %s: %w", j.Device, err)
	}
	return nil
}

// StopReaders ends every reader that still has one of the devices open, and waits until none has, so the devices can
// be removed. A copy that failed on one disk leaves the other disks' readers running.
func (s *Session) StopReaders(ctx context.Context, devices []string) error {
	paths := make([]string, len(devices))
	for i, d := range devices {
		if !deviceRE.MatchString(d) {
			return fmt.Errorf("unsafe device name %q", d)
		}
		paths[i] = "/dev/" + d
	}
	if _, err := s.run(ctx, "reader-stop.sh", map[string]string{"DEVICES": strings.Join(paths, " ")}); err != nil {
		return fmt.Errorf("could not stop the readers of %s: %w", strings.Join(devices, ", "), err)
	}
	return nil
}

// ReaderStatus reads the status file of the reader for a device. It works from any Session on the
// same worker, so a restarted control side picks the copy up again.
func (s *Session) ReaderStatus(ctx context.Context, device string) (reader.Status, error) {
	out, err := s.run(ctx, "reader-status.sh", map[string]string{"STATUS_FILE": ReaderStatusPath(device)})
	if err != nil {
		return reader.Status{}, fmt.Errorf("could not read the reader's status for %s: %w", device, err)
	}
	if strings.TrimSpace(out) == "" {
		return reader.Status{}, fmt.Errorf("the reader for %s has not written a status yet", device)
	}
	var st reader.Status
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return reader.Status{}, fmt.Errorf("the reader's status for %s is unreadable: %w", device, err)
	}
	return st, nil
}
