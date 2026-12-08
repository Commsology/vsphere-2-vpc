package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// A new server that does not answer in the confirm step has its console saved, filtered, in the move's folder before
// the server is deleted or stopped, so a person can read why it did not boot (#161). This holds for a vSphere move,
// which falls back and deletes the server, and for a Veeam move, which stops and keeps it.
func TestConfirmFailureSavesTheConsole(t *testing.T) {
	for name, p := range map[string]plan.Plan{"vsphere": testPlan(), "veeam": veeamPlan()} {
		t.Run(name, func(t *testing.T) {
			var w *world
			var e *Engine
			if name == "veeam" {
				vw, ve := newVeeamWorld(t, p)
				w, e = vw.world, ve
			} else {
				w, e = newWorld(t)
			}
			w.console = "Kernel panic: VFS unable to mount root fs; key s3cr3t"
			e.d.Redact = func(s string) string { return strings.ReplaceAll(s, "s3cr3t", "****") }
			w.probeErr = context.DeadlineExceeded
			rec, err := e.Move(context.Background(), p, Options{ID: "c1"})
			if err == nil || rec.Outcome.FailedStep != "10-confirm" {
				t.Fatalf("err %v outcome %+v", err, rec.Outcome)
			}
			path, _ := w.st.LogPath("c1", store.ConsoleFile)
			b, err := os.ReadFile(path)
			if err != nil || string(b) != "Kernel panic: VFS unable to mount root fs; key ****" {
				t.Fatalf("saved %q %v", b, err)
			}
			if !strings.Contains(rec.Outcome.Error, "serial console output is saved") {
				t.Fatalf("the outcome does not say the console is saved: %q", rec.Outcome.Error)
			}
		})
	}
}

// When the console cannot be read either, nothing is saved and the outcome does not say it was.
func TestConfirmFailureWithAnUnreadableConsoleSavesNothing(t *testing.T) {
	w, e := newWorld(t)
	w.consoleErr = errors.New("websocket refused")
	w.probeErr = context.DeadlineExceeded
	rec, _ := e.Move(context.Background(), testPlan(), Options{ID: "c1"})
	path, _ := w.st.LogPath("c1", store.ConsoleFile)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a console file was saved: %v", err)
	}
	if strings.Contains(rec.Outcome.Error, "saved") || !strings.Contains(rec.Outcome.Error, "websocket refused") {
		t.Fatalf("outcome %q", rec.Outcome.Error)
	}
}

// A server that answers has no console saved: the copy is for a server that did not boot.
func TestConfirmSuccessSavesNoConsole(t *testing.T) {
	w, e := newWorld(t)
	if _, err := e.Move(context.Background(), testPlan(), Options{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	path, _ := w.st.LogPath("c1", store.ConsoleFile)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a console file was saved: %v", err)
	}
}

// A console read cut at the keep limit can start with only part of a secret, which the filter cannot match, so the
// partial first line is dropped before the filter runs and the copy is saved.
func TestConfirmFailureDropsAPartialFirstLineBeforeSaving(t *testing.T) {
	w, e := newWorld(t)
	secret := "s3cr3t-key-value"
	head := secret[6:] + "\n" // the end of a secret, cut at the start of the read
	w.console = head + strings.Repeat("x", vpc.ConsoleKeepBytes-len(head)-len("login: ")) + "login: "
	e.d.Redact = func(s string) string { return strings.ReplaceAll(s, secret, "****") }
	w.probeErr = context.DeadlineExceeded
	_, _ = e.Move(context.Background(), testPlan(), Options{ID: "c1"})
	path, _ := w.st.LogPath("c1", store.ConsoleFile)
	b, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(b), secret[6:]) || !strings.HasSuffix(string(b), "login: ") {
		t.Fatalf("saved %d bytes, starts %q, %v", len(b), string(b)[:min(20, len(b))], err)
	}
}
