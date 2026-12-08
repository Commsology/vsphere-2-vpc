package guestcutover

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type nftCall struct {
	stdin string
	args  []string
}

func TestNftFenceOnLoadsARuleSetThatDropsAllInboundExceptLoopbackAndTheWorker(t *testing.T) {
	var calls []nftCall
	f := NftFence{Run: func(_ context.Context, stdin string, args ...string) error {
		calls = append(calls, nftCall{stdin, args})
		return nil
	}}
	if err := f.On([]string{"10.1.0.4", "fd00::4"}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || strings.Join(calls[0].args, " ") != "-f -" {
		t.Fatalf("calls %+v", calls)
	}
	rules := calls[0].stdin
	for _, want := range []string{
		"table inet v2v_guest",
		"hook input priority -400",
		`iifname "lo" accept`,
		"ip saddr 10.1.0.4 accept",
		"ip6 saddr fd00::4 accept",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("%q missing from the rule set:\n%s", want, rules)
		}
	}
	lines := strings.Split(strings.TrimSpace(rules), "\n")
	if strings.TrimSpace(lines[len(lines)-3]) != "drop" {
		t.Fatalf("the last rule of the chain must drop:\n%s", rules)
	}
	if strings.Contains(rules, "established") {
		t.Fatalf("established connections must be dropped too:\n%s", rules)
	}
}

func TestNftFenceRefusesAnAddressThatIsNotAnAddress(t *testing.T) {
	f := NftFence{Run: func(context.Context, string, ...string) error { t.Fatal("nft ran"); return nil }}
	if err := f.On([]string{"10.1.0.4 accept; flush ruleset"}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestNftFenceNeedsAtLeastOneAddress(t *testing.T) {
	f := NftFence{Run: func(context.Context, string, ...string) error { t.Fatal("nft ran"); return nil }}
	if err := f.On(nil); err == nil {
		t.Fatal("a fence that lets nothing through would cut the worker off")
	}
}

func TestNftFenceOffDeletesTheTableAndSaysNothingWhenItIsAlreadyGone(t *testing.T) {
	var args []string
	f := NftFence{Run: func(_ context.Context, _ string, a ...string) error {
		args = a
		return errors.New("No such file or directory")
	}}
	if err := f.Off(); err != nil {
		t.Fatalf("a missing table is not an error: %v", err)
	}
	if strings.Join(args, " ") != "delete table inet v2v_guest" {
		t.Fatalf("args %v", args)
	}
}

func TestNftFenceOffReportsAnyOtherError(t *testing.T) {
	f := NftFence{Run: func(context.Context, string, ...string) error { return errors.New("Operation not permitted") }}
	if err := f.Off(); err == nil {
		t.Fatal("expected an error")
	}
}
