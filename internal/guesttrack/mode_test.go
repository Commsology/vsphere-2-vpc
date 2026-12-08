package guesttrack

import (
	"strings"
	"testing"
)

func TestSelectModeByKernelRelease(t *testing.T) {
	for _, tc := range []struct {
		release string
		track   bool
	}{
		{"6.8.0-1069-ibm", true},
		{"5.14.0-570.17.1.el9_6.x86_64", true},
		{"5.15.0", true},
		{"5.14", true},
		{"5.13.19", false},
		{"4.18.0-553.el8_10.x86_64", false},
		{"3.10.0-1160.el7.x86_64", false},
		{"10.1.0", true},
		{"", false},
		{"banana", false},
		{"6.8-rc1", true},
	} {
		m := SelectMode(tc.release, "none [integrity] confidentiality\n")
		if (m.Kind == TrackWithBPF) != tc.track {
			t.Errorf("release %q: kind %v, want track=%v (warning %q)", tc.release, m.Kind, tc.track, m.Warning)
		}
		if !tc.track && m.Warning == "" {
			t.Errorf("release %q: compare-only needs a warning", tc.release)
		}
	}
}

func TestOldKernelWarningNamesTheKernelAndTheFloor(t *testing.T) {
	m := SelectMode("4.18.0-553.el8_10.x86_64", "")
	if !strings.Contains(m.Warning, "4.18") || !strings.Contains(m.Warning, "5.14") {
		t.Fatalf("warning %q must name the kernel and 5.14", m.Warning)
	}
}

func TestSelectModeByLockdown(t *testing.T) {
	for _, tc := range []struct {
		content string
		track   bool
	}{
		{"[none] integrity confidentiality\n", true},
		{"none [integrity] confidentiality\n", true},
		{"none integrity [confidentiality]\n", false},
		{"", true}, // no lockdown file: the Lockdown module is not built in
	} {
		m := SelectMode("6.8.0", tc.content)
		if (m.Kind == TrackWithBPF) != tc.track {
			t.Errorf("lockdown %q: kind %v, want track=%v", tc.content, m.Kind, tc.track)
		}
		if !tc.track && !strings.Contains(m.Warning, "lockdown") {
			t.Errorf("lockdown %q: warning %q must say lockdown", tc.content, m.Warning)
		}
	}
}
