package pkgmirror

import (
	"errors"
	"net"
	"sort"
	"strings"
	"testing"
)

// resolver answers from a table; a host not in it does not resolve.
func resolver(table map[string]string) Resolver {
	return func(h string) ([]net.IP, error) {
		if a, ok := table[h]; ok {
			var ips []net.IP
			for _, s := range strings.Split(a, ",") {
				ips = append(ips, net.ParseIP(s))
			}
			return ips, nil
		}
		return nil, errors.New("no such host")
	}
}

var public = resolver(map[string]string{
	"archive.ubuntu.com": "91.189.91.82", "de.archive.ubuntu.com": "141.30.13.20", "security.ubuntu.com": "91.189.91.83",
	"deb.debian.org": "151.101.2.132", "security.debian.org": "199.232.178.132", "mirror.corp.example": "10.1.2.3", "evil.example": "169.254.169.254",
	"ibm.example": "161.26.0.7", "rebind.archive.ubuntu.com": "166.9.1.1,91.189.91.82",
})

func filter(system, list string, operator ...string) Result {
	return Filter(system, operator, map[string][]byte{"etc/apt/sources.list": []byte(list)}, public)
}

func kept(r Result) string { return string(r.Files["etc/apt/sources.list"]) }

func TestKeepsOnlyTheDistributionsMirrors(t *testing.T) {
	r := filter("ubuntu", `deb http://archive.ubuntu.com/ubuntu noble main
deb http://de.archive.ubuntu.com/ubuntu noble main
deb https://security.ubuntu.com/ubuntu noble-security main
deb http://deb.debian.org/debian bookworm main
deb http://mirror.corp.example/ubuntu noble main
`)
	if r.Kept != 3 || strings.Contains(kept(r), "debian") || strings.Contains(kept(r), "corp") {
		t.Errorf("kept %d:\n%s", r.Kept, kept(r))
	}
	if strings.Join(r.Dropped, ",") != "deb.debian.org,mirror.corp.example" {
		t.Errorf("dropped %v", r.Dropped)
	}
	d := filter("debian", "deb http://deb.debian.org/debian bookworm main\ndeb http://security.debian.org/debian-security bookworm-security main\ndeb http://archive.ubuntu.com/ubuntu x main\n")
	if d.Kept != 2 {
		t.Errorf("debian kept %d", d.Kept)
	}
}

func TestOperatorMirrorsAreAddedAndSubdomainsMatchOnlyAWildcard(t *testing.T) {
	r := filter("ubuntu", "deb http://mirror.corp.example/ubuntu noble main\n", "mirror.corp.example")
	if r.Kept != 1 {
		t.Errorf("an operator host was dropped: %v", r.Dropped)
	}
	// archive.ubuntu.com itself is not a *.archive.ubuntu.com name, and a lookalike is not a subdomain.
	if r := filter("ubuntu", "deb http://notarchive.ubuntu.com/ubuntu noble main\ndeb http://archive.ubuntu.com.evil.example/u n m\n"); r.Kept != 0 {
		t.Errorf("a lookalike host was kept: %s", kept(r))
	}
}

func TestOnlyHTTPAndHTTPSAreKept(t *testing.T) {
	r := filter("ubuntu", "deb ftp://archive.ubuntu.com/ubuntu noble main\ndeb file:/srv/m ./\ndeb cdrom:[Ubuntu] noble main\ndeb copy:/x ./\ndeb rsh://archive.ubuntu.com/u n m\ndeb https://archive.ubuntu.com:8443/ubuntu noble main\n")
	if r.Kept != 1 || !strings.Contains(kept(r), ":8443") {
		t.Errorf("kept %d:\n%s", r.Kept, kept(r))
	}
}

func TestBlockedAddressesAreRefusedEvenWhenTheOperatorListsThem(t *testing.T) {
	for _, h := range []string{"169.254.169.254", "[fe80::1]", "127.0.0.1", "[::1]", "161.26.4.4", "166.8.0.1", "166.11.255.1"} {
		r := filter("ubuntu", "deb http://"+h+"/ubuntu noble main\n", strings.Trim(h, "[]"))
		if r.Kept != 0 {
			t.Errorf("%s was kept", h)
		}
	}
	// 166.12.0.0 is outside 166.8.0.0/14, and an IP literal that is not listed is dropped.
	if r := filter("ubuntu", "deb http://166.12.0.1/u n m\n", "166.12.0.1"); r.Kept != 1 {
		t.Error("an address outside the refused ranges was dropped although listed")
	}
	if r := filter("ubuntu", "deb http://8.8.8.8/u n m\n"); r.Kept != 0 {
		t.Error("an unlisted IP literal was kept")
	}
}

func TestAHostThatResolvesIntoARefusedRangeIsDropped(t *testing.T) {
	for _, h := range []string{"evil.example", "ibm.example", "rebind.archive.ubuntu.com", "unresolvable.archive.ubuntu.com"} {
		r := filter("ubuntu", "deb http://"+h+"/ubuntu noble main\n", "evil.example", "ibm.example")
		if r.Kept != 0 {
			t.Errorf("%s was kept", h)
		}
	}
}

func TestInsecureOptionsAreDroppedAndSignedByIsKeptOnlyInTheKeyring(t *testing.T) {
	r := filter("ubuntu", `deb [arch=amd64 trusted=yes signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] http://archive.ubuntu.com/ubuntu noble main
deb [ allow-insecure=yes allow-downgrade-to-insecure=yes allow-weak=yes signed-by=/etc/apt/keyrings/x.gpg ] http://archive.ubuntu.com/ubuntu noble universe
deb [signed-by=/etc/shadow] http://archive.ubuntu.com/ubuntu noble multiverse
deb [signed-by=/usr/share/keyrings/../../shadow] http://archive.ubuntu.com/ubuntu noble restricted
`)
	got := kept(r)
	for _, bad := range []string{"trusted", "allow-insecure", "allow-weak", "allow-downgrade", "/etc/shadow", "/usr/share/keyrings", "/etc/apt/keyrings", ".."} {
		if strings.Contains(got, bad) {
			t.Errorf("%q survives:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "signed-by="+KeysDir+"/ubuntu-archive-keyring.gpg") || !strings.Contains(got, "signed-by="+KeysDir+"/x.gpg") {
		t.Errorf("a keyring path was not moved into the keys directory:\n%s", got)
	}
	if r.Kept != 4 {
		t.Errorf("kept %d", r.Kept)
	}
}

func TestDeb822SourcesAreFilteredPerStanza(t *testing.T) {
	in := `Types: deb
URIs: http://archive.ubuntu.com/ubuntu http://evil.example/u
Suites: noble
Components: main
Trusted: yes
Allow-Insecure: yes
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://mirror.corp.example/x
Suites: noble
Signed-By:
 -----BEGIN PGP PUBLIC KEY BLOCK-----
 abc
 -----END PGP PUBLIC KEY BLOCK-----

# comment
Types: deb
URIs: https://security.ubuntu.com/ubuntu
Suites: noble-security
`
	r := Filter("ubuntu", nil, map[string][]byte{"etc/apt/sources.list.d/ubuntu.sources": []byte(in)}, public)
	got := string(r.Files["etc/apt/sources.list.d/ubuntu.sources"])
	if r.Kept != 2 || strings.Contains(got, "evil") || strings.Contains(got, "corp") || strings.Contains(got, "PGP") ||
		strings.Contains(strings.ToLower(got), "trusted") || strings.Contains(strings.ToLower(got), "allow-insecure") {
		t.Errorf("kept %d:\n%s", r.Kept, got)
	}
	if !strings.Contains(got, "Signed-By: "+KeysDir+"/ubuntu-archive-keyring.gpg") || !strings.Contains(got, "security.ubuntu.com") {
		t.Errorf("lost what should stay:\n%s", got)
	}
	if strings.Join(r.Dropped, ",") != "evil.example,mirror.corp.example" {
		t.Errorf("dropped %v", r.Dropped)
	}
}

func TestCredentialsAreNeverKeptOrReported(t *testing.T) {
	r := filter("ubuntu", "deb http://user:s3cret@archive.ubuntu.com/ubuntu noble main\ndeb http://tok:pw@mirror.corp.example/u n m\n")
	all := kept(r) + strings.Join(r.Dropped, ",")
	if strings.Contains(all, "s3cret") || strings.Contains(all, "tok") || strings.Contains(all, "pw@") || strings.Contains(all, "user") {
		t.Errorf("a credential survives: %s", all)
	}
	if r.Kept != 1 || r.Dropped[0] != "mirror.corp.example" {
		t.Errorf("kept %d dropped %v", r.Kept, r.Dropped)
	}
}

func TestOnlySourceFilesAreReturned(t *testing.T) {
	r := Filter("ubuntu", nil, map[string][]byte{"etc/apt/apt.conf.d/99proxy": []byte("Acquire::http::Proxy \"http://169.254.169.254\";"), "etc/apt/sources.list": []byte("deb http://archive.ubuntu.com/ubuntu n m\n")}, public)
	if len(r.Files) != 1 {
		t.Errorf("files %v", r.Files)
	}
}

func TestOperatorHosts(t *testing.T) {
	got := OperatorHosts(" Mirror.Corp.Example, ,*.cache.example,mirror.corp.example ")
	if strings.Join(got, "|") != "mirror.corp.example|*.cache.example" {
		t.Errorf("%v", got)
	}
	for _, bad := range []string{"http://x.example", "x.example/path", "a b", "user@x.example"} {
		if _, err := ParseOperatorHosts(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestEveryRefusedRange(t *testing.T) {
	for ip, want := range map[string]bool{"169.254.0.1": true, "fe80::abcd": true, "127.5.5.5": true, "::1": true, "161.26.255.255": true,
		"166.8.0.0": true, "166.11.255.255": true, "166.7.255.255": false, "166.12.0.0": false, "161.27.0.0": false, "91.189.91.82": false, "0.0.0.0": true} {
		if BlockedIP(net.ParseIP(ip)) != want {
			t.Errorf("%s: want blocked=%v", ip, want)
		}
	}
}

const debianMirrors = "etc/apt/mirrors/debian.list"

func TestAMirrorFileSourceNamedAsAFileURIIsReplacedLikeAPathSource(t *testing.T) {
	files := map[string][]byte{
		"etc/apt/sources.list":                  []byte("# sources are in sources.list.d\n"),
		"etc/apt/sources.list.d/debian.sources": []byte("Types: deb\nURIs: mirror+file:///etc/apt/mirrors/debian.list\nSuites: bookworm bookworm-updates bookworm-backports\nComponents: main\n\nTypes: deb\nURIs: mirror+file:///etc/apt/mirrors/debian-security.list\nSuites: bookworm-security\nComponents: main\n"),
		debianMirrors:                           []byte("https://deb.debian.org/debian\n"),
		"etc/apt/mirrors/debian-security.list":  []byte("https://deb.debian.org/debian-security\n"),
	}
	r := Filter("debian", nil, files, public)
	got := string(r.Files["etc/apt/sources.list.d/debian.sources"])
	if r.Kept != 2 || len(r.Dropped) != 0 || strings.Contains(got, "mirror+file") ||
		!strings.Contains(got, "URIs: https://deb.debian.org/debian\n") || !strings.Contains(got, "URIs: https://deb.debian.org/debian-security\n") {
		t.Errorf("kept %d dropped %v:\n%s", r.Kept, r.Dropped, got)
	}
}

func TestAMirrorFileSourceIsReplacedByTheAddressesInTheFileThatPassTheHostRule(t *testing.T) {
	files := map[string][]byte{
		"etc/apt/sources.list":                  []byte("deb mirror+file:/etc/apt/mirrors/debian.list bookworm main\n"),
		"etc/apt/sources.list.d/debian.sources": []byte("Types: deb\nURIs: mirror+file:/etc/apt/mirrors/debian.list\nSuites: bookworm-backports\nComponents: main\n"),
		debianMirrors:                           []byte("# mirrors\nhttps://deb.debian.org/debian/\tpriority:1\nhttp://mirror.corp.example/debian/\nhttp://evil.example/debian/\n"),
	}
	r := Filter("debian", nil, files, public)
	if got := string(r.Files["etc/apt/sources.list"]); got != "deb https://deb.debian.org/debian/ bookworm main\n" {
		t.Errorf("list:\n%s", got)
	}
	if got := string(r.Files["etc/apt/sources.list.d/debian.sources"]); !strings.Contains(got, "URIs: https://deb.debian.org/debian/\n") || strings.Contains(got, "mirror+file") {
		t.Errorf("deb822:\n%s", got)
	}
	if r.Kept != 2 || strings.Join(r.Dropped, ",") != "evil.example,mirror.corp.example" {
		t.Errorf("kept %d dropped %v", r.Kept, r.Dropped)
	}
	op := Filter("debian", []string{"mirror.corp.example"}, files, public)
	if !strings.Contains(string(op.Files["etc/apt/sources.list"]), "http://mirror.corp.example/debian/ bookworm main") {
		t.Errorf("the operator setting did not apply to a listed mirror:\n%s", op.Files["etc/apt/sources.list"])
	}
}

func TestAMirrorFileSourceWithNoUsableFileIsDropped(t *testing.T) {
	for name, files := range map[string]map[string][]byte{
		"missing":   {"etc/apt/sources.list": []byte("deb mirror+file:/etc/apt/mirrors/debian.list bookworm main\n")},
		"outside":   {"etc/apt/sources.list": []byte("deb mirror+file:/etc/shadow bookworm main\n"), "etc/shadow": []byte("http://deb.debian.org/debian/\n")},
		"traversal": {"etc/apt/sources.list": []byte("deb mirror+file:/etc/apt/../shadow bookworm main\n"), "etc/shadow": []byte("http://deb.debian.org/debian/\n")},
		"nested":    {"etc/apt/sources.list": []byte("deb mirror+file:/etc/apt/mirrors/a.list bookworm main\n"), "etc/apt/mirrors/a.list": []byte("mirror+file:/etc/apt/mirrors/a.list\n")},
	} {
		r := Filter("debian", nil, files, public)
		if r.Kept != 0 || len(r.Dropped) == 0 {
			t.Errorf("%s: kept %d dropped %v", name, r.Kept, r.Dropped)
		}
	}
}

func TestSourceFilesWithUnsafeNamesAreDropped(t *testing.T) {
	line := []byte("deb http://archive.ubuntu.com/ubuntu noble main\n")
	files := map[string][]byte{"etc/apt/sources.list": line}
	for _, n := range []string{"ok-1.list", "a b.list", "g*.list", "q?.list", "[x].list", "sub/x.list", "d$.list", "ok.sources"} {
		files["etc/apt/sources.list.d/"+n] = line
	}
	res := Filter("ubuntu", nil, files, public)
	var got []string
	for n := range res.Files {
		got = append(got, n)
	}
	sort.Strings(got)
	want := []string{"etc/apt/sources.list", "etc/apt/sources.list.d/ok-1.list", "etc/apt/sources.list.d/ok.sources"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %q, want %q", got, want)
	}
}
