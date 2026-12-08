// Copied from veeam-vpc-restore@14e0e58 internal/runner/codes_test.go; changed: the codes of the move runner's refusals and of a resume at start, in place of the restore runner's codes.

package runner

import (
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestTheRunnerCodesAreInTheTable(t *testing.T) {
	for code, kind := range map[string]help.Kind{
		"nfc-connections-over-limit": help.Refusal,
		"move-limit-reached":         help.Refusal,
		"move-target-in-use":         help.Refusal,
		"move-vm-in-use":             help.Refusal,
		"resume-at-start-refused":    help.Warning,
		"record-unreadable":          help.Warning,
		"moves-unlistable":           help.Warning,
		"batch-not-found":            help.Refusal,
		"batch-no-warm-moves":        help.Refusal,
		"batch-entry-start-refused":  help.Warning,
	} {
		e, ok := help.Lookup(code)
		if !ok || e.Kind != kind {
			t.Errorf("%s: in table %v, entry %+v, want kind %s", code, ok, e, kind)
		}
	}
}

func TestTheLimitRefusalNamesTheSetting(t *testing.T) {
	want := "10 moves are running, the most v2vd runs at once (V2V_MAX_MOVES); wait for one to end, or raise the limit and restart v2vd"
	if got := help.Text("move-limit-reached", 10); got != want {
		t.Fatalf("text %q", got)
	}
}
