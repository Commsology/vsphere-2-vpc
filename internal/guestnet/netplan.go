package guestnet

import (
	"bytes"
	"io"

	"gopkg.in/yaml.v3"
)

func mapIndex(m *yaml.Node, key string) int {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

func mapGet(m *yaml.Node, key string) *yaml.Node {
	if i := mapIndex(m, key); i >= 0 {
		return m.Content[i+1]
	}
	return nil
}

func mapDelete(m *yaml.Node, key string) bool {
	i := mapIndex(m, key)
	if i < 0 {
		return false
	}
	m.Content = append(m.Content[:i], m.Content[i+2:]...)
	return true
}

func str(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

// parseNetplan returns the top mapping of a netplan file. ok is false when the file is not valid YAML or not a
// mapping; an empty file gives a nil mapping and ok true.
func parseNetplan(data []byte) (doc *yaml.Node, root *yaml.Node, ok bool) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	doc = &yaml.Node{}
	if err := dec.Decode(doc); err != nil && err != io.EOF {
		return nil, nil, false
	}
	// A file of several documents would lose all but the first when written back.
	if err := dec.Decode(&yaml.Node{}); err != io.EOF {
		return nil, nil, false
	}
	if doc.Kind == 0 {
		return doc, nil, true
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, false
	}
	return doc, doc.Content[0], true
}

// netplanCards returns the ethernets mapping of a netplan file.
func netplanEthernets(root *yaml.Node) *yaml.Node {
	eth := mapGet(mapGet(root, "network"), "ethernets")
	if eth == nil || eth.Kind != yaml.MappingNode {
		return nil
	}
	return eth
}

func netplanBindings(f File) []binding {
	_, root, ok := parseNetplan(f.Data)
	eth := netplanEthernets(root)
	if !ok || eth == nil {
		return nil
	}
	var out []binding
	for i := 1; i < len(eth.Content); i += 2 {
		card := eth.Content[i]
		if mac := mapGet(mapGet(card, "match"), "macaddress"); mac != nil {
			b := binding{kind: kindNetplan, path: f.Path, mac: normMAC(mac.Value)}
			if n := mapGet(card, "set-name"); n != nil {
				b.name = n.Value
			}
			out = append(out, b)
		}
	}
	return out
}

// netplanMembers lists the card ids that a bridge, bond, VRF or VLAN names in any of the guest's netplan files.
func netplanMembers(files []File) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		if kindOf(f.Path) != kindNetplan {
			continue
		}
		_, root, ok := parseNetplan(f.Data)
		if !ok {
			continue
		}
		network := mapGet(root, "network")
		for _, kind := range []string{"bridges", "bonds", "vrfs"} {
			devs := mapGet(network, kind)
			if devs == nil || devs.Kind != yaml.MappingNode {
				continue
			}
			for i := 1; i < len(devs.Content); i += 2 {
				if list := mapGet(devs.Content[i], "interfaces"); list != nil && list.Kind == yaml.SequenceNode {
					for _, n := range list.Content {
						out[n.Value] = true
					}
				}
			}
		}
		if vlans := mapGet(network, "vlans"); vlans != nil && vlans.Kind == yaml.MappingNode {
			for i := 1; i < len(vlans.Content); i += 2 {
				if link := mapGet(vlans.Content[i], "link"); link != nil {
					out[link.Value] = true
				}
			}
		}
	}
	return out
}

// editNetplan works on yaml nodes so comments and the other cards stay as they were. A file that does not parse
// is left alone and reported. When cloud-init will set up the network, the carried card is removed, unless a
// bridge, bond, VRF or VLAN names it (members): netplan refuses every file when one names a card no file defines.
// Such a card is kept and matched by the old name, or left as it is when there is no old name; with no rename
// rule neither matches the new card, so cloud-init's settings bring it up, as before this rewrite.
func editNetplan(f File, carried, oldName string, live bool, members map[string]bool) edit {
	doc, root, ok := parseNetplan(f.Data)
	if !ok {
		return edit{unreadable: true}
	}
	eth := netplanEthernets(root)
	if eth == nil {
		return edit{}
	}
	changed, carriedCard, removedCard, macSet := false, false, false, false
	var kept []*yaml.Node
	var memberKept []string
	for i := 0; i+1 < len(eth.Content); i += 2 {
		key, card := eth.Content[i], eth.Content[i+1]
		match := mapGet(card, "match")
		if mac := mapGet(match, "macaddress"); carried != "" && mac != nil && normMAC(mac.Value) == carried {
			switch {
			case live && members[key.Value]:
				memberKept = append(memberKept, key.Value)
				if oldName != "" {
					changed = true
					mapDelete(card, "set-name")
					match.Content = []*yaml.Node{str("name"), str(oldName)}
				}
			case live:
				carriedCard, changed, removedCard = true, true, true
				continue
			default:
				carriedCard, changed = true, true
				mapDelete(card, "set-name")
				k, v := "driver", "virtio_net"
				if oldName != "" {
					k, v = "name", oldName
				}
				match.Content = []*yaml.Node{str(k), str(v)}
			}
		}
		if mapDelete(card, "macaddress") {
			changed, macSet = true, true
		}
		kept = append(kept, key, card)
	}
	if !changed {
		return edit{memberKept: memberKept}
	}
	if removedCard {
		eth.Content = kept
		if len(kept) == 0 {
			mapDelete(mapGet(root, "network"), "ethernets")
		}
		if netplanEmpty(root) {
			return edit{remove: true, carriedCard: true}
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return edit{unreadable: true}
	}
	if err := enc.Close(); err != nil {
		return edit{unreadable: true}
	}
	return edit{data: buf.Bytes(), changed: true, carriedCard: carriedCard, memberKept: memberKept, macSet: macSet}
}

// netplanEmpty says no device is left in the file: only version and renderer remain under network.
func netplanEmpty(root *yaml.Node) bool {
	network := mapGet(root, "network")
	if network == nil || network.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(network.Content); i += 2 {
		if k := network.Content[i].Value; k != "version" && k != "renderer" {
			return false
		}
	}
	return len(root.Content) == 2
}
