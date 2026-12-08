package mapping

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const labYAML = `name: lab
networks:
  "VM Network": v2v-b12-subnet
datastores:
  nfs-ds1: general-purpose
resourceGroup: vsphere-2-vpc-rg
tags: ["project:vsphere-2-vpc"]
`

func lab() Mapping {
	return Mapping{
		Name:          "lab",
		Networks:      map[string]string{"VM Network": "v2v-b12-subnet"},
		Datastores:    map[string]string{"nfs-ds1": "general-purpose"},
		ResourceGroup: "vsphere-2-vpc-rg",
		Tags:          []string{"project:vsphere-2-vpc"},
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if got := help.CodeOf(err); got != code {
		t.Fatalf("code = %q (%v), want %q", got, err, code)
	}
}

func TestParseReadsThePlansExampleAndMarshalRoundTrips(t *testing.T) {
	m, err := Parse([]byte(labYAML))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m, lab()) {
		t.Fatalf("parsed %+v", m)
	}
	b, err := Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(b)
	if err != nil || !reflect.DeepEqual(again, m) {
		t.Fatalf("round trip gave %+v, %v", again, err)
	}
}

func TestParseRefusesAFieldItDoesNotKnow(t *testing.T) {
	_, err := Parse([]byte(labYAML + "colour: red\n"))
	wantCode(t, err, "mapping-invalid")
}

func TestValidate(t *testing.T) {
	for name, edit := range map[string]func(*Mapping){
		"empty name":          func(m *Mapping) { m.Name = "" },
		"upper case name":     func(m *Mapping) { m.Name = "Lab" },
		"name with a slash":   func(m *Mapping) { m.Name = "a/b" },
		"name starts with -":  func(m *Mapping) { m.Name = "-lab" },
		"name too long":       func(m *Mapping) { m.Name = "a" + strings.Repeat("a", 63) },
		"unknown profile":     func(m *Mapping) { m.Datastores["nfs-ds1"] = "fast" },
		"empty network key":   func(m *Mapping) { m.Networks[""] = "s" },
		"empty subnet":        func(m *Mapping) { m.Networks["VM Network"] = "" },
		"empty datastore key": func(m *Mapping) { m.Datastores[""] = "sdp" },
	} {
		m := lab()
		edit(&m)
		wantCode(t, m.Validate(), "mapping-invalid")
		t.Log(name, m.Validate())
	}
	if err := lab().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyNetworksAndDatastoresAreAllowed(t *testing.T) {
	if err := (Mapping{Name: "empty"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSaveWritesPrivateFilesAndLoadReadsThemBack(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if err := s.Save(lab()); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "mappings", "lab.yaml")
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v, %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Dir(p)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v, %v", fi, err)
	}
	got, err := s.Load("lab")
	if err != nil || !reflect.DeepEqual(got, lab()) {
		t.Fatalf("loaded %+v, %v", got, err)
	}
}

func TestSaveRefusesAnInvalidMappingAndWritesNothing(t *testing.T) {
	dir := t.TempDir()
	m := lab()
	m.Name = "Bad Name"
	wantCode(t, NewStore(dir).Save(m), "mapping-invalid")
	if _, err := os.Stat(filepath.Join(dir, "mappings")); !os.IsNotExist(err) {
		t.Fatalf("mappings directory exists: %v", err)
	}
}

func TestLoadOfAMissingOrBadNameIsMappingNotFound(t *testing.T) {
	s := NewStore(t.TempDir())
	_, err := s.Load("nope")
	wantCode(t, err, "mapping-not-found")
	_, err = s.Load("../etc/passwd")
	wantCode(t, err, "mapping-not-found")
}

func TestLoadOfAFileThatIsInvalidIsMappingInvalid(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "mappings"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mappings", "lab.yaml"), []byte("name: lab\ncolour: red\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := NewStore(dir).Load("lab")
	wantCode(t, err, "mapping-invalid")
}

func TestListIsSortedByNameAndEmptyWhenNoneExist(t *testing.T) {
	s := NewStore(t.TempDir())
	if got, err := s.List(); err != nil || len(got) != 0 {
		t.Fatalf("empty list = %v, %v", got, err)
	}
	for _, n := range []string{"zeta", "alpha", "mid"} {
		if err := s.Save(Mapping{Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range got {
		names = append(names, m.Name)
	}
	if !reflect.DeepEqual(names, []string{"alpha", "mid", "zeta"}) {
		t.Fatalf("names = %v", names)
	}
}

func TestDeleteRemovesAMappingAndAMissingOneIsMappingNotFound(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := s.Save(lab()); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("lab"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Load("lab")
	wantCode(t, err, "mapping-not-found")
	wantCode(t, s.Delete("lab"), "mapping-not-found")
}

func TestParseReadsSecurityGroupsAndSSHKeyAndAnOldFileStillParses(t *testing.T) {
	m, err := Parse([]byte(labYAML + "securityGroups: [v2v-ssh, v2v-app]\nsshKey: v2v-key\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.SecurityGroups, []string{"v2v-ssh", "v2v-app"}) || m.SSHKey != "v2v-key" {
		t.Fatalf("mapping %+v", m)
	}
	b, err := Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(b)
	if err != nil || !reflect.DeepEqual(back, m) {
		t.Fatalf("round trip %+v %v", back, err)
	}
	old, err := Marshal(lab())
	if err != nil || strings.Contains(string(old), "securityGroups") || strings.Contains(string(old), "sshKey") {
		t.Fatalf("an old mapping must not gain the new fields: %s %v", old, err)
	}
}

func TestValidateRefusesAnEmptySecurityGroupName(t *testing.T) {
	m := lab()
	m.SecurityGroups = []string{"v2v-ssh", ""}
	wantCode(t, m.Validate(), "mapping-invalid")
}

const perSourceYAML = labYAML + `sources:
  paris-vc:
    networks:
      "VM Network": v2v-paris-subnet
    datastores:
      nfs-ds1: 5iops-tier
`

func TestAMappingFileWithNoSourcesBlockReadsAndWritesUnchanged(t *testing.T) {
	m, err := Parse([]byte(labYAML))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Sources) != 0 {
		t.Fatalf("sources = %v", m.Sources)
	}
	b, err := Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "sources") {
		t.Fatalf("a mapping with no per-source block wrote one:\n%s", b)
	}
}

func TestParseReadsAPerSourceBlockAndStillRefusesUnknownFields(t *testing.T) {
	m, err := Parse([]byte(perSourceYAML))
	if err != nil {
		t.Fatal(err)
	}
	want := Tables{Networks: map[string]string{"VM Network": "v2v-paris-subnet"}, Datastores: map[string]string{"nfs-ds1": "5iops-tier"}}
	if !reflect.DeepEqual(m.Sources["paris-vc"], want) {
		t.Fatalf("sources = %+v", m.Sources)
	}
	_, err = Parse([]byte(perSourceYAML + "    tags: [x]\n"))
	wantCode(t, err, "mapping-invalid")
}

func TestValidateChecksAPerSourceBlockLikeTheSharedTables(t *testing.T) {
	m := lab()
	m.Sources = map[string]Tables{"paris-vc": {Datastores: map[string]string{"ds": "no-such-profile"}}}
	wantCode(t, m.Validate(), "mapping-invalid")
	m.Sources = map[string]Tables{"paris-vc": {Networks: map[string]string{"n": ""}}}
	wantCode(t, m.Validate(), "mapping-invalid")
}

func TestNetworkAndDatastoreTakeTheSourcesBlockBeforeTheSharedTable(t *testing.T) {
	m, err := Parse([]byte(perSourceYAML))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Network("paris-vc", "VM Network"); got != "v2v-paris-subnet" {
		t.Fatalf("paris network = %q", got)
	}
	if got, _ := m.Network("london-vc", "VM Network"); got != "v2v-b12-subnet" {
		t.Fatalf("london network = %q", got)
	}
	if got, _ := m.Datastore("paris-vc", "nfs-ds1"); got != "5iops-tier" {
		t.Fatalf("paris datastore = %q", got)
	}
	if got, _ := m.Datastore("", "nfs-ds1"); got != "general-purpose" {
		t.Fatalf("no source datastore = %q", got)
	}
	if _, ok := m.Network("paris-vc", "Other"); ok {
		t.Fatal("an unmapped network was found")
	}
}

func TestCheckSourcesRefusesASourceNotConfigured(t *testing.T) {
	m, err := Parse([]byte(perSourceYAML))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CheckSources([]string{"london-vc", "paris-vc"}); err != nil {
		t.Fatal(err)
	}
	err = m.CheckSources([]string{"london-vc"})
	wantCode(t, err, "mapping-source-unknown")
	if !strings.Contains(err.Error(), "paris-vc") {
		t.Fatalf("the refusal does not name the source: %v", err)
	}
	if err := lab().CheckSources(nil); err != nil {
		t.Fatalf("a mapping with no per-source block needs no source: %v", err)
	}
}

func TestWithoutSourcesDropsBlocksOfSourcesThatAreGone(t *testing.T) {
	m, err := Parse([]byte(perSourceYAML))
	if err != nil {
		t.Fatal(err)
	}
	kept, gone := m.WithoutSources([]string{"london-vc"})
	if len(kept.Sources) != 0 || !reflect.DeepEqual(gone, []string{"paris-vc"}) {
		t.Fatalf("kept %v gone %v", kept.Sources, gone)
	}
	if len(m.Sources) != 1 {
		t.Fatal("the original mapping was changed")
	}
}
