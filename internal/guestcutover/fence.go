package guestcutover

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

const nftTable = "v2v_guest"

// NftFence is the fence for Linux: an nftables table that drops every inbound packet, established connections included,
// except from loopback and from the allowed addresses. It sits at priority -400, ahead of connection tracking, and holds
// nothing on disk: it is removed by Off, by uninstall, and by a reboot.
type NftFence struct {
	// Run runs nft with args and stdin; the Linux program passes it exec.
	Run func(ctx context.Context, stdin string, args ...string) error
}

// On loads the rule set. The table is deleted first if an earlier stop left one.
func (f NftFence) On(allow []string) error {
	if len(allow) == 0 {
		return errors.New("a fence that lets nothing through would cut the worker off")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "add table inet %[1]s\ndelete table inet %[1]s\ntable inet %[1]s {\n\tchain input {\n\t\ttype filter hook input priority -400; policy accept;\n\t\tiifname \"lo\" accept\n", nftTable)
	for _, a := range allow {
		addr, err := netip.ParseAddr(a)
		if err != nil {
			return fmt.Errorf("%q is not an address", a)
		}
		family := "ip"
		if addr.Is6() {
			family = "ip6"
		}
		fmt.Fprintf(&b, "\t\t%s saddr %s accept\n", family, addr)
	}
	b.WriteString("\t\tdrop\n\t}\n}\n")
	return f.Run(context.Background(), b.String(), "-f", "-")
}

// Off deletes the table. A table that is already gone is not an error.
func (f NftFence) Off() error {
	err := f.Run(context.Background(), "", "delete", "table", "inet", nftTable)
	if err != nil && !strings.Contains(err.Error(), "No such file or directory") {
		return err
	}
	return nil
}
