package guestnet

import "strings"

func isEthernetSection(s string) bool { return s == "ethernet" || s == "802-3-ethernet" }

// keyfileKV reads a key=value line of a keyfile.
func keyfileKV(line string) (key, val string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
		return "", "", false
	}
	k, v, found := strings.Cut(line, "=")
	if !found {
		return "", "", false
	}
	return strings.TrimSpace(k), strings.TrimSpace(v), true
}

func keyfileSection(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
		return line[1 : len(line)-1], true
	}
	return "", false
}

// keyfileValues returns the mac-address (in an ethernet section) and the interface-name (in [connection]).
func keyfileValues(data []byte) (mac, name string) {
	section := ""
	for _, line := range strings.Split(string(data), "\n") {
		if s, ok := keyfileSection(line); ok {
			section = s
			continue
		}
		k, v, ok := keyfileKV(line)
		switch {
		case !ok:
		case k == "mac-address" && isEthernetSection(section):
			mac = normMAC(v)
		case k == "interface-name" && section == "connection":
			name = v
		}
	}
	return mac, name
}

func keyfileBindings(f File) []binding {
	mac, name := keyfileValues(f.Data)
	if mac == "" {
		return nil
	}
	return []binding{{kind: kindKeyfile, path: f.Path, mac: mac, name: name}}
}

// editKeyfile removes cloned-mac-address from every keyfile. The carried card's keyfile loses mac-address and gets
// interface-name (the old name) instead; when cloud-init will set up the network the file goes.
func editKeyfile(f File, carried, oldName string, live bool) edit {
	mac, name := keyfileValues(f.Data)
	isCarried := carried != "" && mac == carried
	if isCarried && live {
		return edit{remove: true, carriedCard: true}
	}
	var out []string
	changed := false
	section := ""
	lastInConnection := -1 // index in out of the last key line of [connection]
	haveConnection := false
	for _, line := range strings.Split(string(f.Data), "\n") {
		if s, ok := keyfileSection(line); ok {
			section = s
			if s == "connection" {
				haveConnection = true
				lastInConnection = len(out)
			}
			out = append(out, line)
			continue
		}
		k, _, ok := keyfileKV(line)
		if ok && isEthernetSection(section) && (k == "cloned-mac-address" || (k == "mac-address" && isCarried)) {
			changed = true
			continue
		}
		out = append(out, line)
		if ok && section == "connection" {
			lastInConnection = len(out) - 1
		}
	}
	if isCarried && oldName != "" && name == "" {
		changed = true
		add := "interface-name=" + oldName
		if haveConnection {
			out = append(out[:lastInConnection+1], append([]string{add}, out[lastInConnection+1:]...)...)
		} else {
			out = append([]string{"[connection]", add, ""}, out...)
		}
	}
	if !changed {
		return edit{}
	}
	return edit{data: []byte(strings.Join(out, "\n")), changed: true, carriedCard: isCarried}
}
