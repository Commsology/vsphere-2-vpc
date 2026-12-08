// Package mapping keeps named mappings: where the vCenter networks and datastores of a move land in VPC, and the
// resource group and tags its resources get (spec section 14.2). A mapping is one YAML file in the data directory.
package mapping

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

// Mapping is one saved mapping. Networks maps a vCenter network name to a VPC subnet name or id; Datastores maps a
// vCenter datastore name to a VPC volume profile.
type Mapping struct {
	Name          string            `yaml:"name" json:"name"`
	Networks      map[string]string `yaml:"networks,omitempty" json:"networks,omitempty"`
	Datastores    map[string]string `yaml:"datastores,omitempty" json:"datastores,omitempty"`
	ResourceGroup string            `yaml:"resourceGroup,omitempty" json:"resourceGroup,omitempty"`
	Tags          []string          `yaml:"tags,omitempty" json:"tags,omitempty"`
	// SecurityGroups are the security groups of the new server and its worker, and SSHKey the key of the new server,
	// for a plan whose request names none.
	SecurityGroups []string `yaml:"securityGroups,omitempty" json:"securityGroups,omitempty"`
	SSHKey         string   `yaml:"sshKey,omitempty" json:"sshKey,omitempty"`
	// Sources gives a source of its own networks and datastores, by source name. For a VM from that source they are
	// looked up before Networks and Datastores; resource group and tags stay shared.
	Sources map[string]Tables `yaml:"sources,omitempty" json:"sources,omitempty"`
}

// Tables are the networks and datastores one source has of its own.
type Tables struct {
	Networks   map[string]string `yaml:"networks,omitempty" json:"networks,omitempty"`
	Datastores map[string]string `yaml:"datastores,omitempty" json:"datastores,omitempty"`
}

// Network is the subnet the mapping gives a network of a source: the source's own block first, then the shared table.
func (m Mapping) Network(source, network string) (string, bool) {
	if v, ok := m.Sources[source].Networks[network]; ok {
		return v, true
	}
	v, ok := m.Networks[network]
	return v, ok
}

// Datastore is the volume profile the mapping gives a datastore of a source: the source's own block first, then the
// shared table.
func (m Mapping) Datastore(source, datastore string) (string, bool) {
	if v, ok := m.Sources[source].Datastores[datastore]; ok {
		return v, true
	}
	v, ok := m.Datastores[datastore]
	return v, ok
}

// CheckSources refuses a mapping whose per-source blocks name a source that is not in known.
func (m Mapping) CheckSources(known []string) error {
	for _, name := range sortedKeys(m.Sources) {
		if !slices.Contains(known, name) {
			return help.Errorf("mapping-source-unknown", name, m.Name)
		}
	}
	return nil
}

// WithoutSources is a copy of the mapping without the blocks of sources not in known, and the names it dropped.
func (m Mapping) WithoutSources(known []string) (Mapping, []string) {
	var gone []string
	kept := map[string]Tables{}
	for _, name := range sortedKeys(m.Sources) {
		if slices.Contains(known, name) {
			kept[name] = m.Sources[name]
		} else {
			gone = append(gone, name)
		}
	}
	if len(kept) == 0 {
		kept = nil
	}
	m.Sources = kept
	return m, gone
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func invalid(format string, args ...any) error {
	return help.Errorf("mapping-invalid", fmt.Sprintf(format, args...))
}

// Marshal writes a mapping as YAML.
func Marshal(m Mapping) ([]byte, error) { return yaml.Marshal(m) }

// Parse reads a mapping, refusing fields it does not know, and checks it.
func Parse(b []byte) (Mapping, error) {
	var m Mapping
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return Mapping{}, invalid("%v", err)
	}
	return m, m.Validate()
}

// Validate checks the name and the volume profiles. A subnet value is only checked to be non-empty; it is checked
// against VPC when a plan uses it.
func (m Mapping) Validate() error {
	if !nameRE.MatchString(m.Name) {
		return invalid("the name %q must be 1 to 63 characters: lower-case letters, digits and hyphens, starting with a letter or digit", m.Name)
	}
	if err := validateTables("", m.Networks, m.Datastores); err != nil {
		return err
	}
	for _, g := range m.SecurityGroups {
		if g == "" {
			return invalid("a security group name is empty")
		}
	}
	for _, name := range sortedKeys(m.Sources) {
		if name == "" {
			return invalid("a source name is empty")
		}
		if err := validateTables(" of source "+name, m.Sources[name].Networks, m.Sources[name].Datastores); err != nil {
			return err
		}
	}
	return nil
}

func validateTables(where string, networks, datastores map[string]string) error {
	for network, subnet := range networks {
		if network == "" || subnet == "" {
			return invalid("network %q to subnet %q%s: both the network and the subnet must be named", network, subnet, where)
		}
	}
	for datastore, profile := range datastores {
		if datastore == "" {
			return invalid("a datastore name is empty%s", where)
		}
		if plan.MinVolumeGB(profile) == 0 {
			return invalid("datastore %q maps to volume profile %q%s, which the tool does not know", datastore, profile, where)
		}
	}
	return nil
}

// Store keeps mappings as mappings/<name>.yaml under a data directory.
type Store struct{ dir string }

// NewStore makes a store on a data directory.
func NewStore(dataDir string) *Store { return &Store{dir: filepath.Join(dataDir, "mappings")} }

func (s *Store) path(name string) string { return filepath.Join(s.dir, name+".yaml") }

// Save checks a mapping and writes it, replacing any mapping of the same name.
func (s *Store) Save(m Mapping) error {
	if err := m.Validate(); err != nil {
		return err
	}
	b, err := Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	p := s.path(m.Name)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Load reads the mapping of a name.
func (s *Store) Load(name string) (Mapping, error) {
	if !nameRE.MatchString(name) {
		return Mapping{}, help.Errorf("mapping-not-found", name)
	}
	b, err := os.ReadFile(s.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return Mapping{}, help.Errorf("mapping-not-found", name)
	}
	if err != nil {
		return Mapping{}, err
	}
	m, err := Parse(b)
	if err != nil {
		return Mapping{}, err
	}
	if m.Name != name {
		return Mapping{}, invalid("the file %s.yaml holds a mapping named %q", name, m.Name)
	}
	return m, nil
}

// List reads every mapping, sorted by name.
func (s *Store) List() ([]Mapping, error) {
	files, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []Mapping
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".yaml")
		if !ok {
			continue
		}
		m, err := s.Load(name)
		if err != nil {
			return nil, err
		}
		all = append(all, m)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all, nil
}

// Delete removes the mapping of a name.
func (s *Store) Delete(name string) error {
	if !nameRE.MatchString(name) {
		return help.Errorf("mapping-not-found", name)
	}
	err := os.Remove(s.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return help.Errorf("mapping-not-found", name)
	}
	return err
}
