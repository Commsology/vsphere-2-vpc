package guestnet

import (
	"bytes"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// ClassicInput names the cards of a Classic server by MAC address, as the plan records them: Private are the cards on
// Classic's private network, Public those on the public network. A card is private or public by its MAC address,
// never by its name, which differs between guests (eth0, em1, ens3, bond0).
type ClassicInput struct {
	Private []string
	Public  []string
}

const (
	classUnknown = iota
	classPrivate
	classPublic
)

const ifcfgDir = "/etc/sysconfig/network-scripts"

// card is one network definition in the guest's settings: a netplan ethernet or bond entry, an ifcfg file or a
// NetworkManager keyfile.
type card struct {
	path    string
	kind    int
	section string   // netplan: "ethernets" or "bonds"
	key     string   // netplan: the entry's id
	names   []string // what other settings call the card: ids, device names, interface names
	mac     string
	name    string // the name the card has on the guest, when the settings say
	master  []string
	uuid    string
	bond    bool
	members []string // netplan bond: the ids it lists
	class   int
	member  bool // part of a bond
}

func (c card) is(name string) bool {
	for _, n := range c.names {
		if n == name {
			return true
		}
	}
	return false
}

// RewriteClassic decides the changes for a guest moved from a Classic virtual or bare metal server (spec 5.3, D234).
// VPC gives the new server one card, with its address by DHCP, so the private card becomes that card: its definition
// is replaced by a DHCP one, the public card's definition and every fixed route and gateway in a definition go,
// and a bond of the private ports is replaced by one card under the bond's name. Without a bond the card keeps its
// name. As in Rewrite, a udev rule gives the new card that name, and when cloud-init will set up the network the
// definitions are only removed, because cloud-init names and sets up the card itself. The originals go to BackupDir.
// A card that is neither private nor public is left alone. When no definition of a private card is found nothing is
// changed, and the result says so.
func RewriteClassic(g Guest, in ClassicInput) Result {
	files := append([]File(nil), g.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	priv, pub := macSet(in.Private), macSet(in.Public)

	cards := classicCards(files)
	udevClass := map[string]int{}
	for _, b := range bindings(files) {
		if b.kind == kindUdev && b.name != "" {
			udevClass[b.name] = macClass(b.mac, priv, pub)
		}
	}
	for i := range cards {
		cards[i].class = cardClass(cards[i], priv, pub, udevClass)
	}
	markBonds(cards)

	target := -1
	for i, c := range cards {
		if c.class == classPrivate && !c.member && (target < 0 || (c.bond && !cards[target].bond)) {
			target = i
		}
	}
	if target < 0 {
		return Result{Notes: []help.Message{help.New("note-classic-net-unchanged", strings.Join(in.Private, ", "))}}
	}
	live := cloudInitLive(g)
	name := cards[target].name
	if !nameRE.MatchString(name) {
		name = ""
	}

	var res Result
	touched := map[string]bool{}
	var changedPaths []string
	record := func(f File, e edit) {
		if !touched[f.Path] {
			changedPaths = append(changedPaths, f.Path)
		}
		touched[f.Path] = true
		res.Backup = append(res.Backup, File{Path: BackupDir + f.Path, Mode: f.Mode, Data: f.Data})
		if e.remove {
			res.Remove = append(res.Remove, f.Path)
		} else {
			res.Write = append(res.Write, File{Path: f.Path, Mode: f.Mode, Data: e.data})
		}
	}
	for _, f := range files {
		var e edit
		switch kindOf(f.Path) {
		case kindNetplan:
			var unreadable bool
			if e, unreadable = classicNetplan(f, cards, target, name, live); unreadable {
				res.Notes = append(res.Notes, help.New("note-netplan-unreadable", f.Path))
			}
		case kindIfcfg:
			e = classicIfcfg(f, cards, target, live)
		case kindKeyfile:
			e = classicKeyfile(f, cards, target, name, live)
		}
		if e.changed || e.remove {
			record(f, e)
		}
	}
	if name != "" && !live {
		if rule, backup := renameRule(files, name); rule != nil {
			res.Write = append(res.Write, *rule)
			if backup != nil {
				res.Backup = append(res.Backup, *backup)
			}
		}
	}
	sort.Slice(res.Write, func(i, j int) bool { return res.Write[i].Path < res.Write[j].Path })
	sort.Slice(res.Backup, func(i, j int) bool { return res.Backup[i].Path < res.Backup[j].Path })
	sort.Strings(res.Remove)

	how := name
	switch {
	case live:
		how = "named and set up by cloud-init at first boot"
		if name != "" {
			how += " (it was " + name + ")"
		}
	case name == "":
		how = "matched by its driver (virtio_net)"
	}
	res.Notes = append(res.Notes, help.New("note-classic-net-rewritten", how, strings.Join(changedPaths, ", "), BackupDir))
	return res
}

func macSet(macs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range macs {
		m[normMAC(x)] = true
	}
	return m
}

func macClass(mac string, priv, pub map[string]bool) int {
	switch {
	case priv[mac]:
		return classPrivate
	case pub[mac]:
		return classPublic
	}
	return classUnknown
}

// cardClass is the card's own MAC address when its settings have one, else its name through a udev rule.
func cardClass(c card, priv, pub map[string]bool, udevClass map[string]int) int {
	if c.mac != "" {
		return macClass(c.mac, priv, pub)
	}
	for _, n := range c.names {
		if cl := udevClass[n]; cl != classUnknown {
			return cl
		}
	}
	return classUnknown
}

// markBonds gives each bond the class of its members and marks the members, which go with the bond.
func markBonds(cards []card) {
	for b := range cards {
		if !cards[b].bond {
			continue
		}
		var private, public bool
		for m := range cards {
			if cards[m].bond || !memberOf(cards[m], cards[b]) {
				continue
			}
			cards[m].member = true
			private = private || cards[m].class == classPrivate
			public = public || cards[m].class == classPublic
		}
		switch {
		case private:
			cards[b].class = classPrivate
		case public:
			cards[b].class = classPublic
		}
	}
}

func memberOf(m, bond card) bool {
	for _, ref := range m.master {
		if bond.is(ref) || (bond.uuid != "" && bond.uuid == ref) {
			return true
		}
	}
	for _, id := range bond.members {
		if m.kind == kindNetplan && m.section == "ethernets" && m.is(id) {
			return true
		}
	}
	return false
}

func classicCards(files []File) []card {
	var out []card
	for _, f := range files {
		switch kindOf(f.Path) {
		case kindNetplan:
			out = append(out, netplanCards(f)...)
		case kindIfcfg:
			if path.Dir(f.Path) == ifcfgDir {
				out = append(out, ifcfgCards(f)...)
			}
		case kindKeyfile:
			out = append(out, keyfileCards(f)...)
		}
	}
	return out
}

func netplanCards(f File) []card {
	_, root, ok := parseNetplan(f.Data)
	if !ok {
		return nil
	}
	network := mapGet(root, "network")
	var out []card
	for _, section := range []string{"ethernets", "bonds"} {
		devs := mapGet(network, section)
		if devs == nil || devs.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(devs.Content); i += 2 {
			key, dev := devs.Content[i].Value, devs.Content[i+1]
			c := card{path: f.Path, kind: kindNetplan, section: section, key: key, names: []string{key}, name: key, bond: section == "bonds"}
			if n := mapGet(dev, "set-name"); n != nil {
				c.names, c.name = append(c.names, n.Value), n.Value
			}
			match := mapGet(dev, "match")
			if n := mapGet(match, "name"); n != nil && mapGet(dev, "set-name") == nil {
				c.names, c.name = append(c.names, n.Value), n.Value
			}
			if mac := mapGet(match, "macaddress"); mac != nil {
				c.mac = normMAC(mac.Value)
			}
			if list := mapGet(dev, "interfaces"); c.bond && list != nil && list.Kind == yaml.SequenceNode {
				for _, n := range list.Content {
					c.members = append(c.members, n.Value)
				}
			}
			out = append(out, c)
		}
	}
	return out
}

func ifcfgCards(f File) []card {
	suffix := strings.TrimPrefix(path.Base(f.Path), "ifcfg-")
	if suffix == "lo" {
		return nil
	}
	name := ifcfgValue(f.Data, "DEVICE")
	if name == "" {
		name = suffix
	}
	c := card{path: f.Path, kind: kindIfcfg, names: []string{name}, name: name, mac: normMAC(ifcfgValue(f.Data, "HWADDR"))}
	if m := ifcfgValue(f.Data, "MASTER"); m != "" {
		c.master = []string{m}
	}
	c.bond = ifcfgValue(f.Data, "BONDING_OPTS") != "" || strings.EqualFold(ifcfgValue(f.Data, "TYPE"), "bond")
	return []card{c}
}

// keyfileConnection returns the keys of a keyfile's [connection] section.
func keyfileConnection(data []byte) map[string]string {
	out := map[string]string{}
	section := ""
	for _, line := range strings.Split(string(data), "\n") {
		if s, ok := keyfileSection(line); ok {
			section = s
			continue
		}
		if k, v, ok := keyfileKV(line); ok && section == "connection" {
			out[k] = v
		}
	}
	return out
}

func keyfileCards(f File) []card {
	conn := keyfileConnection(f.Data)
	mac, _ := keyfileValues(f.Data)
	c := card{path: f.Path, kind: kindKeyfile, mac: mac, uuid: conn["uuid"], bond: conn["type"] == "bond", name: conn["interface-name"]}
	for _, n := range []string{conn["interface-name"], conn["id"]} {
		if n != "" {
			c.names = append(c.names, n)
		}
	}
	if m := conn["master"]; m != "" {
		c.master = []string{m}
	}
	return []card{c}
}

// action says what a Classic rewrite does to one definition: replace it with a DHCP one (the target), remove it, or
// leave it.
const (
	keep = iota
	replace
	drop
)

func action(c card, cards []card, target int, live bool) int {
	switch {
	case c.class == classUnknown:
		return keep
	case c.member:
		return drop
	case c.class == classPublic:
		return drop
	case c.path == cards[target].path && c.key == cards[target].key && c.section == cards[target].section && !live:
		return replace
	}
	return drop
}

func cardsIn(cards []card, p string) []card {
	var out []card
	for _, c := range cards {
		if c.path == p {
			out = append(out, c)
		}
	}
	return out
}

func classicIfcfg(f File, cards []card, target int, live bool) edit {
	in := cardsIn(cards, f.Path)
	if len(in) != 1 {
		return edit{}
	}
	switch action(in[0], cards, target, live) {
	case replace:
		return edit{data: []byte("DEVICE=" + in[0].name + "\nBOOTPROTO=dhcp\nONBOOT=yes\n"), changed: true}
	case drop:
		return edit{remove: true}
	}
	return edit{}
}

func classicKeyfile(f File, cards []card, target int, name string, live bool) edit {
	in := cardsIn(cards, f.Path)
	if len(in) != 1 {
		return edit{}
	}
	switch action(in[0], cards, target, live) {
	case replace:
		conn := keyfileConnection(f.Data)
		var b strings.Builder
		b.WriteString("[connection]\n")
		for _, k := range []string{"id", "uuid"} {
			if conn[k] != "" {
				b.WriteString(k + "=" + conn[k] + "\n")
			}
		}
		b.WriteString("type=ethernet\n")
		if name != "" {
			b.WriteString("interface-name=" + name + "\n")
		}
		b.WriteString("\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=ignore\n")
		return edit{data: []byte(b.String()), changed: true}
	case drop:
		return edit{remove: true}
	}
	return edit{}
}

// classicNetplan edits the file's yaml nodes, so comments and the cards that are left stay as they were.
func classicNetplan(f File, cards []card, target int, name string, live bool) (edit, bool) {
	doc, root, ok := parseNetplan(f.Data)
	if !ok {
		return edit{}, true
	}
	network := mapGet(root, "network")
	if network == nil {
		return edit{}, false
	}
	byKey := map[string]card{}
	for _, c := range cardsIn(cards, f.Path) {
		byKey[c.section+"/"+c.key] = c
	}
	var added []*yaml.Node
	changed := false
	for _, section := range []string{"ethernets", "bonds"} {
		devs := mapGet(network, section)
		if devs == nil || devs.Kind != yaml.MappingNode {
			continue
		}
		var kept []*yaml.Node
		for i := 0; i+1 < len(devs.Content); i += 2 {
			key, dev := devs.Content[i], devs.Content[i+1]
			switch action(byKey[section+"/"+key.Value], cards, target, live) {
			case replace:
				changed = true
				match := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{str("match"), nameMatch(name), str("dhcp4"), {Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"}}}
				if section == "ethernets" {
					kept = append(kept, key, match)
				} else {
					added = append(added, key, match)
				}
			case drop:
				changed = true
			default:
				kept = append(kept, key, dev)
			}
		}
		devs.Content = kept
		if len(kept) == 0 && section == "bonds" {
			mapDelete(network, section)
		}
	}
	if !changed {
		return edit{}, false
	}
	if len(added) > 0 {
		eth := netplanEthernets(root)
		if eth == nil {
			eth = &yaml.Node{Kind: yaml.MappingNode}
			network.Content = append(network.Content, str("ethernets"), eth)
		}
		eth.Content = append(eth.Content, added...)
	}
	if eth := netplanEthernets(root); eth != nil && len(eth.Content) == 0 {
		mapDelete(network, "ethernets")
	}
	if netplanEmpty(root) {
		return edit{remove: true}, false
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return edit{}, true
	}
	if err := enc.Close(); err != nil {
		return edit{}, true
	}
	return edit{data: buf.Bytes(), changed: true}, false
}

// nameMatch matches the new card by the name the old card had, or by its driver when the settings give no name.
func nameMatch(name string) *yaml.Node {
	k, v := "driver", "virtio_net"
	if name != "" {
		k, v = "name", name
	}
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{str(k), str(v)}}
}
