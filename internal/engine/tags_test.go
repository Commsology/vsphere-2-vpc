package engine

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

type tagCall struct {
	crns []string
	tags []string
}

// crnLocked hands out the CRN of a resource and remembers its name. The caller holds f.mu.
func (f *fakeVPC) crnLocked(kind, id, name string) string {
	if f.crnNames == nil {
		f.crnNames = map[string]string{}
	}
	crn := "crn:v1:fake:public:is:eu-de:a/acct::" + kind + ":" + id
	f.crnNames[crn] = name
	return crn
}

func (f *fakeVPC) KeyCRN(ctx context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.crnLocked("key", id, f.keys[id]), nil
}

func (f *fakeVPC) Tag(ctx context.Context, crns []string, tags []string) error {
	f.w.log("Tag")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tagErr != nil {
		return f.tagErr
	}
	f.tagCalls = append(f.tagCalls, tagCall{crns: append([]string(nil), crns...), tags: append([]string(nil), tags...)})
	return nil
}

// taggedNames lists the names behind every CRN that was tagged, and fails when a call carried other tags.
func taggedNames(t *testing.T, f *fakeVPC, wantTags []string) []string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.tagCalls {
		if strings.Join(c.tags, ",") != strings.Join(wantTags, ",") {
			t.Errorf("tags on %v = %v, want %v", c.crns, c.tags, wantTags)
		}
		for _, crn := range c.crns {
			out = append(out, f.crnNames[crn])
		}
	}
	sort.Strings(out)
	return out
}

func TestEngineTagsEveryCreatedResource(t *testing.T) {
	w, e := newWorld(t)
	p := testPlan()
	p.Target.Tags = []string{"project:vsphere-2-vpc", "lab"}
	rec := moveOK(t, w, e, p)
	if len(rec.Warnings) != 0 {
		t.Fatalf("warnings: %v", rec.Warnings)
	}
	tagged := strings.Join(taggedNames(t, w.vpc, p.Target.Tags), "|")
	if len(rec.Ledger.Entries) == 0 {
		t.Fatal("empty ledger")
	}
	for _, en := range rec.Ledger.Entries {
		if en.Type == "reserved-ip" {
			continue // VPC hands back no CRN for a reserved IP, so none is tagged
		}
		if !strings.Contains("|"+tagged+"|", "|"+en.Name+"|") {
			t.Errorf("ledger entry %s %s was not tagged; tagged: %s", en.Type, en.Name, tagged)
		}
	}
}

func TestPlanWithoutTagsMakesNoTagCall(t *testing.T) {
	w, e := newWorld(t)
	moveOK(t, w, e, testPlan())
	if w.count("Tag") != 0 {
		t.Fatalf("Tag called without tags: %v", w.calls)
	}
}

func TestTagFailureIsWarning(t *testing.T) {
	w, e := newWorld(t)
	w.vpc.tagErr = errTagging
	p := testPlan()
	p.Target.Tags = []string{"project:vsphere-2-vpc"}
	rec := moveOK(t, w, e, p)
	if rec.Outcome.Status != store.StatusSucceeded {
		t.Fatalf("outcome %+v", rec.Outcome)
	}
	if len(rec.Warnings) == 0 || !strings.Contains(strings.Join(rec.Warnings, "|"), "tagging index unavailable") {
		t.Fatalf("warnings %v", rec.Warnings)
	}
	if w.count("Tag") < 2 {
		t.Fatalf("a tag failure should be retried, calls: %v", w.calls)
	}
}

var errTagging = errorString("tagging index unavailable")

type errorString string

func (e errorString) Error() string { return string(e) }
