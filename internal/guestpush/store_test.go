package guestpush

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestStoreKeepsTheMovesFileOwnerOnlyAndOffersItWithItsInstallCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agents")
	s := NewStore(dir)
	if err := s.Put("m-1", "linux", []byte("LINUX-FILE")); err != nil {
		t.Fatal(err)
	}
	d, err := s.AgentFile("m-1")
	if err != nil {
		t.Fatal(err)
	}
	if string(d.Data) != "LINUX-FILE" || d.Name != "v2v-guest" || d.Install != CustomerInstallLinux {
		t.Fatalf("%+v", d)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("%d files", len(entries))
	}
	if st, _ := os.Stat(filepath.Join(dir, entries[0].Name())); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode %v", st.Mode().Perm())
	}
}

func TestStoreOffersAWindowsFileUnderItsWindowsName(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := s.Put("m-2", "windows", []byte("WIN")); err != nil {
		t.Fatal(err)
	}
	d, err := s.AgentFile("m-2")
	if err != nil || d.Name != WindowsAgentName || d.Install != CustomerInstallWindows {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestStoreRemoveDeletesTheFileAndAMoveWithNoFileIsUnavailable(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.Put("m-1", "linux", []byte("x"))
	if err := s.Remove("m-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentFile("m-1"); help.CodeOf(err) != "agent-file-unavailable" {
		t.Fatalf("code %q", help.CodeOf(err))
	}
	if err := s.Remove("m-1"); err != nil {
		t.Fatalf("removing twice: %v", err)
	}
}

func TestStoreRefusesAMoveIDThatIsNotAPlainName(t *testing.T) {
	s := NewStore(t.TempDir())
	for _, id := range []string{"", "../x", "a/b", `a\b`, ".."} {
		if err := s.Put(id, "linux", []byte("x")); err == nil {
			t.Errorf("Put(%q) was accepted", id)
		}
		if _, err := s.AgentFile(id); help.CodeOf(err) != "agent-file-unavailable" {
			t.Errorf("AgentFile(%q) code %q", id, help.CodeOf(err))
		}
	}
	if err := s.Put("m-1", "plan9", []byte("x")); err == nil {
		t.Error("an unknown system was accepted")
	}
}
