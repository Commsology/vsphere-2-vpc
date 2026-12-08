package source

import (
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

func TestFindVMByNameReturnsItsMoref(t *testing.T) {
	s := newVCSim(t)
	f, ok := s.src.(Finder)
	if !ok {
		t.Fatal("the vSphere source must be a Finder")
	}
	got, err := f.FindVM(s.ctx, "DC0_H0_VM0")
	if err != nil {
		t.Fatal(err)
	}
	if got != s.vm.Reference().Value {
		t.Fatalf("got %q, want %q", got, s.vm.Reference().Value)
	}
}

func TestFindVMKeepsAMorefAsItIs(t *testing.T) {
	s := newVCSim(t)
	got, err := s.src.(Finder).FindVM(s.ctx, "vm-123")
	if err != nil || got != "vm-123" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFindVMNoSuchNameIsACodedError(t *testing.T) {
	s := newVCSim(t)
	_, err := s.src.(Finder).FindVM(s.ctx, "no-such-vm")
	if help.CodeOf(err) != "vm-not-found" || !strings.Contains(err.Error(), "no-such-vm") {
		t.Fatalf("err %v", err)
	}
}
