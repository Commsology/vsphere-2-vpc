package guestnet

import (
	"regexp"
	"strings"
)

var (
	udevAddrRE = regexp.MustCompile(`ATTR\{address\}\s*==\s*"([^"]*)"`)
	udevNameRE = regexp.MustCompile(`(?:^|[\s,])NAME\s*=\s*"([^"]*)"`)
)

// udevBindings reads the rules that name a card by MAC address. Such a file is never rewritten: the only one
// that matters, 70-persistent-net.rules, is deleted by guest-fix.sh, and the name it gives is kept by our rule.
func udevBindings(f File) []binding {
	var out []binding
	for _, line := range strings.Split(string(f.Data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		m := udevAddrRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		b := binding{kind: kindUdev, path: f.Path, mac: normMAC(m[1])}
		if n := udevNameRE.FindStringSubmatch(line); n != nil {
			b.name = n[1]
		}
		out = append(out, b)
	}
	return out
}
