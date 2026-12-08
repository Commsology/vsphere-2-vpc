package settings

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The folders whose source reads settings; a folder named here that holds no Go files fails the test.
var readers = []string{"../cli", "../moves", "../vbr", "../hyperv", "../ocpv", "../classic", "../sources", "../pkgmirror", "../../cmd/v2vd"}

var settingName = regexp.MustCompile(`^(IC_API_KEY|GOVC_[A-Z]+|VBR_[A-Z_]*[A-Z]|HYPERV_[A-Z0-9_]*[A-Z0-9]|OCPV_[A-Z_]*[A-Z]|CLASSIC_[A-Z_]*[A-Z]|V2V_[A-Z_]*[A-Z])$`)

// sourceReads is every variable name the source of the readers folders names, with where. A pattern row of the table,
// such as V2V_SRC_<NAME>_PASSWORD, is read when the source holds the pattern's fixed parts, V2V_SRC_ and _PASSWORD, as
// strings: the code builds the name from them.
func sourceReads(t *testing.T) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	found := map[string][]string{}
	literals := map[string]string{}
	for _, dir := range readers {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s holds no Go files", dir)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				name, _ := strconv.Unquote(lit.Value)
				if settingName.MatchString(name) {
					found[name] = append(found[name], fset.Position(lit.Pos()).String())
				}
				literals[name] = fset.Position(lit.Pos()).String()
				return true
			})
		}
	}
	for _, g := range Groups {
		for _, v := range g.Vars {
			prefix, suffix, ok := v.Pattern()
			if !ok {
				continue
			}
			if at, ok := literals[prefix]; ok {
				if _, ok := literals[suffix]; ok {
					found[v.Name] = append(found[v.Name], at)
				}
			}
		}
	}
	if len(found) == 0 {
		t.Fatal("the scan found no variable at all, so it checks nothing")
	}
	return found
}

// Every variable the source names is in the table, so the reference page cannot miss one.
func TestEveryVariableReadIsInTheTable(t *testing.T) {
	listed := map[string]bool{}
	for _, g := range Groups {
		for _, v := range g.Vars {
			listed[v.Name] = true
			if strings.TrimSpace(v.Description) == "" {
				t.Errorf("%s: %s has no description", g.Program, v.Name)
			}
		}
	}
	for name, where := range sourceReads(t) {
		if !listed[name] && !strings.Contains(name, "<") {
			t.Errorf("%s: the source reads %s, which internal/settings does not list", where[0], name)
		}
	}
}

// Every variable the table lists is read somewhere, so the reference page names no setting that does nothing.
func TestEveryVariableInTheTableIsRead(t *testing.T) {
	read := sourceReads(t)
	for _, g := range Groups {
		for _, v := range g.Vars {
			if len(read[v.Name]) == 0 {
				t.Errorf("%s: %s is in the table but no source file reads it", g.Program, v.Name)
			}
		}
	}
}

func TestTheTableHoldsTheV2vdAndV2vVariables(t *testing.T) {
	want := map[string][]string{
		"v2vd": {"IC_API_KEY", "GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT", "V2V_ACCESS_GROUP_ID", "V2V_LISTEN",
			"V2V_DATA_DIR", "V2V_TLS_CERT", "V2V_TLS_KEY", "V2V_IAM_URL", "V2V_PRIVATE_ENDPOINTS", "V2V_MAX_MOVES", "V2V_DEFAULT_TAGS", "V2V_WORKER_IMAGE", "V2V_WORKER_SUBNET", "V2V_BM_PACKAGE_MIRRORS", "V2V_REUSE_ALLOW_UNOWNED",
			"VBR_URL", "VBR_USERNAME", "VBR_PASSWORD", "VBR_CA_FILE", "VBR_INSECURE_TLS",
			"HYPERV_URL", "HYPERV_USERNAME", "HYPERV_PASSWORD", "HYPERV_SHARE", "HYPERV_CA_FILE", "HYPERV_CERT_SHA256", "HYPERV_INSECURE_TLS", "HYPERV_SMB_NO_ENCRYPTION", "HYPERV_AUTH", "HYPERV_KRB_REALM", "HYPERV_KRB_KDC", "HYPERV_HOST_ADDR",
			"OCPV_API_URL", "OCPV_TOKEN", "OCPV_CA_FILE", "OCPV_INSECURE_TLS", "CLASSIC_API_KEY", "CLASSIC_ALLOW_RESCUE", "CLASSIC_COS_INSTANCE", "CLASSIC_COS_API_KEY",
			"V2V_SOURCES_FILE", "V2V_ENV_FILE", "V2V_SRC_<NAME>_USERNAME", "V2V_SRC_<NAME>_PASSWORD", "V2V_SRC_<NAME>_TOKEN"},
		"v2v": {"V2V_URL", "V2V_TOKEN", "IC_API_KEY", "V2V_IAM_URL", "V2V_CA_FILE", "V2V_TLS_FINGERPRINT", "V2V_DATA_DIR", "V2V_WORKER_IMAGE", "V2V_WORKER_SUBNET", "V2V_BM_PACKAGE_MIRRORS", "V2V_REUSE_ALLOW_UNOWNED", "GOVC_URL", "GOVC_USERNAME",
			"GOVC_PASSWORD", "GOVC_THUMBPRINT", "VBR_URL", "VBR_USERNAME", "VBR_PASSWORD", "VBR_CA_FILE", "VBR_INSECURE_TLS",
			"HYPERV_URL", "HYPERV_USERNAME", "HYPERV_PASSWORD", "HYPERV_SHARE", "HYPERV_CA_FILE", "HYPERV_CERT_SHA256", "HYPERV_INSECURE_TLS", "HYPERV_SMB_NO_ENCRYPTION", "HYPERV_AUTH", "HYPERV_KRB_REALM", "HYPERV_KRB_KDC", "HYPERV_HOST_ADDR",
			"OCPV_API_URL", "OCPV_TOKEN", "OCPV_CA_FILE", "OCPV_INSECURE_TLS", "CLASSIC_API_KEY", "CLASSIC_ALLOW_RESCUE", "CLASSIC_COS_INSTANCE", "CLASSIC_COS_API_KEY", "V2V_SOURCES_FILE"},
	}
	secret := map[string]bool{"IC_API_KEY": true, "GOVC_PASSWORD": true, "V2V_TOKEN": true, "VBR_PASSWORD": true, "HYPERV_PASSWORD": true, "OCPV_TOKEN": true, "CLASSIC_API_KEY": true, "CLASSIC_COS_API_KEY": true,
		"V2V_SRC_<NAME>_PASSWORD": true, "V2V_SRC_<NAME>_TOKEN": true}
	// The GOVC_*, VBR_* and HYPERV_* variables are source groups, of which v2vd needs at least one complete, so none is required by itself.
	required := map[string]bool{"IC_API_KEY": true, "V2V_ACCESS_GROUP_ID": true}
	if len(Groups) != len(want) {
		t.Fatalf("%d groups, want %d", len(Groups), len(want))
	}
	for _, g := range Groups {
		names, ok := want[g.Program]
		if !ok {
			t.Fatalf("unexpected program %q", g.Program)
		}
		got := map[string]Var{}
		for _, v := range g.Vars {
			got[v.Name] = v
		}
		if len(got) != len(names) || len(g.Vars) != len(names) {
			t.Errorf("%s lists %d variables, want %d", g.Program, len(g.Vars), len(names))
		}
		for _, n := range names {
			v, ok := got[n]
			if !ok {
				t.Errorf("%s does not list %s", g.Program, n)
				continue
			}
			if v.Secret != secret[n] {
				t.Errorf("%s %s: Secret = %v", g.Program, n, v.Secret)
			}
			if g.Program == "v2vd" && v.Required != required[n] {
				t.Errorf("v2vd %s: Required = %v", n, v.Required)
			}
		}
	}
}

func TestSourceGroupsAreMarked(t *testing.T) {
	for _, g := range Groups {
		for _, v := range g.Vars {
			want := ""
			switch {
			case strings.HasPrefix(v.Name, "GOVC_"):
				want = SourceVCenter
			case strings.HasPrefix(v.Name, "VBR_"):
				want = SourceVBR
			case strings.HasPrefix(v.Name, "HYPERV_"):
				want = SourceHyperV
			case strings.HasPrefix(v.Name, "OCPV_"):
				want = SourceOCPV
			case strings.HasPrefix(v.Name, "CLASSIC_"):
				want = SourceClassic
			}
			if v.Source != want {
				t.Errorf("%s %s: Source = %q, want %q", g.Program, v.Name, v.Source, want)
			}
		}
	}
}

func TestDefaults(t *testing.T) {
	if DefaultListen != ":8443" || DefaultMaxMoves != 10 || DefaultIAMURL != "https://iam.cloud.ibm.com" ||
		DefaultPrivateIAMURL != "https://private.iam.cloud.ibm.com" {
		t.Fatal("a default changed")
	}
}

// The server and the command line keep their moves in the same folder unless someone says otherwise, so a
// move started by one is found by the other.
func TestDataDirDefaultMatchesCLI(t *testing.T) {
	if DefaultDataDirName != ".v2v" {
		t.Fatalf("DefaultDataDirName = %q", DefaultDataDirName)
	}
	src, err := os.ReadFile("../cli/cli.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `filepath.Join(home, "`+DefaultDataDirName+`")`) {
		t.Fatalf("the CLI's --data-dir default is not %q in the home directory", DefaultDataDirName)
	}
}

// The guide's settings page names exactly the variables in the table: none the code does not read, and none missing.
func TestEveryGuideSettingIsInTheTable(t *testing.T) {
	page, err := os.ReadFile("../../docs/guide/settings.md")
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, m := range regexp.MustCompile("`([A-Z][A-Z0-9_]+)`").FindAllStringSubmatch(string(page), -1) {
		if settingName.MatchString(m[1]) {
			named[m[1]] = true
		}
	}
	for _, m := range regexp.MustCompile("`(V2V_SRC_<NAME>_[A-Z]+)`").FindAllStringSubmatch(string(page), -1) {
		named[m[1]] = true
	}
	listed := map[string]bool{}
	for _, g := range Groups {
		for _, v := range g.Vars {
			listed[v.Name] = true
			if !named[v.Name] {
				t.Errorf("the guide's settings page does not name %s", v.Name)
			}
		}
	}
	for n := range named {
		if !listed[n] && !matchesAPattern(n) {
			t.Errorf("the guide's settings page names %s, which internal/settings does not list", n)
		}
	}
}

// matchesAPattern says whether a name, such as V2V_SRC_LONDON_VC_PASSWORD, is one of a pattern row's family.
func matchesAPattern(name string) bool {
	for _, g := range Groups {
		for _, v := range g.Vars {
			if _, _, ok := v.Pattern(); ok && v.Matches(name) {
				return true
			}
		}
	}
	return false
}

// A pattern row stands for a family of variables: its <NAME> is a source's name in upper case with hyphens as
// underscores, so it is one or more upper-case letters, digits and underscores, starting with a letter or digit.
func TestAPatternRowMatchesItsFamilyOnly(t *testing.T) {
	v := Var{Name: "V2V_SRC_<NAME>_PASSWORD"}
	prefix, suffix, ok := v.Pattern()
	if !ok || prefix != "V2V_SRC_" || suffix != "_PASSWORD" {
		t.Fatalf("%q %q %v", prefix, suffix, ok)
	}
	for name, want := range map[string]bool{"V2V_SRC_LONDON_VC_PASSWORD": true, "V2V_SRC_2ND_PASSWORD": true, "V2V_SRC__PASSWORD": false,
		"V2V_SRC_PASSWORD": false, "V2V_SRC_LONDON_VC_TOKEN": false, "V2V_SRC_london_PASSWORD": false} {
		if v.Matches(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
	plain := Var{Name: "V2V_LISTEN"}
	if _, _, ok := plain.Pattern(); ok || !plain.Matches("V2V_LISTEN") || plain.Matches("V2V_LISTENER") {
		t.Fatal("a plain row is its own name only")
	}
}
