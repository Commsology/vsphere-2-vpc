package plan

import (
	"strings"
	"testing"
)

func TestPlanCheckRefusesBadTag(t *testing.T) {
	for _, bad := range []string{"", "has/slash", "key:val@ue", strings.Repeat("a", 129), "ünï", ":", "k:", ":v"} {
		p := validPlan()
		p.Target.Tags = []string{"project:ok", bad}
		if errs := p.Check(subnetCIDR); !hasCode(errs, "plan-bad-tag") {
			t.Errorf("tag %q not refused: %v", bad, errs)
		}
	}
}

func TestPlanCheckAcceptsGoodTags(t *testing.T) {
	p := validPlan()
	p.Target.Tags = []string{"project:vsphere-2-vpc", "lab", "cost centre_1.2", strings.Repeat("a", 128)}
	if errs := p.Check(subnetCIDR); len(errs) != 0 {
		t.Fatalf("good tags refused: %v", errs)
	}
}

func TestTagsSurviveMarshalAndParse(t *testing.T) {
	p := validPlan()
	p.Target.Tags = []string{"project:x", "lab"}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "tags:") {
		t.Fatalf("no tags key: %s", b)
	}
	got, err := Parse(b)
	if err != nil || strings.Join(got.Target.Tags, ",") != "project:x,lab" {
		t.Fatalf("got %v %v", got.Target.Tags, err)
	}
}
