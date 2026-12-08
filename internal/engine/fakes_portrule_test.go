package engine

import (
	"context"
	"fmt"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// fport is one inbound rule of the fake VPC: made is false for a rule that was there before the move.
type fport struct {
	id    string
	group string
	port  int
	from  string
	open  bool
	made  bool
}

func (f *fakeVPC) OpenPort(ctx context.Context, vpcName string, groups []string, port int, from string) (vpc.OpenedPort, error) {
	if err := f.w.log("OpenPort"); err != nil {
		return vpc.OpenedPort{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.portGroups = append(f.portGroups, append([]string(nil), groups...))
	group := "sg-default"
	if len(groups) > 0 {
		group = groups[0]
	}
	if f.portBefore {
		r := &fport{id: "rule-old", group: group, port: port, from: from, open: true}
		f.ports = append(f.ports, r)
		return vpc.OpenedPort{GroupID: group, RuleID: r.id}, nil
	}
	r := &fport{id: fmt.Sprintf("rule-%d", len(f.ports)+1), group: group, port: port, from: from, open: true, made: true}
	f.ports = append(f.ports, r)
	return vpc.OpenedPort{GroupID: group, RuleID: r.id, Created: true}, nil
}

func (f *fakeVPC) ClosePort(ctx context.Context, o vpc.OpenedPort) error {
	if err := f.w.log("ClosePort"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.ports {
		if r.id == o.RuleID && r.group == o.GroupID {
			r.open = false
		}
	}
	return nil
}

// openPorts is how many of the rules the fake holds are open now.
func (f *fakeVPC) openPorts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.ports {
		if r.open {
			n++
		}
	}
	return n
}

var _ vpc.PortOpener = (*fakeVPC)(nil)
