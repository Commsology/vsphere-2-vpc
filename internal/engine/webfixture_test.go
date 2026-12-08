package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var updateFixtures = flag.Bool("update", false, "rewrite the move records in web/testdata from what the engine records")

// The web page's tests read move records from web/testdata. Each one is the record the engine writes for a real
// failure, made here with the fakes, so a page test cannot pass on a record the engine never produces.
func TestWebFixturesMatchWhatTheEngineRecords(t *testing.T) {
	fixed := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		file  string
		setup func(w *veeamWorld)
	}{
		// VBR accepted the publish but its answer was lost: the tidy-up keeps the vbr-publish entry open with no id
		{"move-publish-lost.json", func(w *veeamWorld) { w.fail["Publish"] = errors.New("reply lost") }},
		// the new server did not answer: a Veeam move stops it and keeps it, with its volumes, for diagnosis
		{"move-veeam-confirm-failed.json", func(w *veeamWorld) { w.probeErr = context.DeadlineExceeded }},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			p := veeamPlan()
			w, e := newVeeamWorld(t, p)
			e.d.Now = func() time.Time { return fixed }
			c.setup(w)
			rec, _ := e.Move(context.Background(), p, Options{ID: "m1a2b3c4", StartedBy: "ann@example.com (iam-1)"})
			got, err := json.MarshalIndent(rec, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			path := filepath.Join("..", "..", "web", "testdata", c.file)
			if *updateFixtures {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(want, got) {
				t.Fatalf("%s does not match what the engine records (%v); run go test ./internal/engine -run TestWebFixtures -update and check the page tests", path, err)
			}
		})
	}
}
