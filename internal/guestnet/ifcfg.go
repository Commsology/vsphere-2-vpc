package guestnet

import (
	"path"
	"strings"
)

// ifcfgKV reads a KEY=value line; the value loses its quotes.
func ifcfgKV(line string) (key, val string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	k, v, found := strings.Cut(line, "=")
	if !found {
		return "", "", false
	}
	return strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`), true
}

func ifcfgValue(data []byte, want string) string {
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := ifcfgKV(line); ok && k == want {
			return v
		}
	}
	return ""
}

func ifcfgBindings(f File) []binding {
	hw := normMAC(ifcfgValue(f.Data, "HWADDR"))
	if hw == "" {
		return nil
	}
	name := ifcfgValue(f.Data, "DEVICE")
	if name == "" {
		name = strings.TrimPrefix(path.Base(f.Path), "ifcfg-")
	}
	return []binding{{kind: kindIfcfg, path: f.Path, mac: hw, name: name}}
}

// editIfcfg removes the lines that set a MAC address (MACADDR, LLADDR) from every file, and HWADDR from the carried
// card's file. When cloud-init will set up the network the carried card's file goes. A static file stays static
// here; guest-fix.sh turns it into DHCP afterwards.
func editIfcfg(f File, carried string, live bool) edit {
	isCarried := carried != "" && normMAC(ifcfgValue(f.Data, "HWADDR")) == carried
	if isCarried && live {
		return edit{remove: true, carriedCard: true}
	}
	var out []string
	changed := false
	for _, line := range strings.Split(string(f.Data), "\n") {
		k, _, ok := ifcfgKV(line)
		if ok && (k == "MACADDR" || k == "LLADDR" || (k == "HWADDR" && isCarried)) {
			changed = true
			continue
		}
		out = append(out, line)
	}
	if !changed {
		return edit{}
	}
	return edit{data: []byte(strings.Join(out, "\n")), changed: true, carriedCard: isCarried}
}
