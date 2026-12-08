package sources

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	secretPW    = "pw-do-not-print-7781"
	secretToken = "token-do-not-print-5523"
	thumb       = "AA:BB:CC:THUMB-do-not-print"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// file returns a readFile that answers path with body and fails for every other path.
func file(path, body string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if p != path {
			return nil, fs.ErrNotExist
		}
		return []byte(body), nil
	}
}

func noFile(string) ([]byte, error) { return nil, errors.New("no file should be read") }

func legacyVCenter() map[string]string {
	return map[string]string{"GOVC_URL": "vc.example", "GOVC_USERNAME": "admin", "GOVC_PASSWORD": secretPW, "GOVC_THUMBPRINT": thumb}
}

const twoVCentersAndAVBR = `sources:
  - name: london-vc
    kind: vcenter
    url: https://vc-london.example.com/sdk
    thumbprint: AB:CD
    default: true
  - name: paris-vc
    kind: vcenter
    url: https://VC-Paris.example.com:443/sdk
    thumbprint: 12:34
    ip: 10.40.0.7
  - name: paris-vbr
    kind: vbr
    url: https://10.40.0.20:9419
    insecureTls: true
`

func withFile(e map[string]string) map[string]string {
	e["V2V_SOURCES_FILE"] = "/etc/v2vd-sources.yaml"
	return e
}

// withLogins gives each named file source a user name, a password and a token, so a test of something else loads.
func withLogins(e map[string]string, names ...string) map[string]string {
	for _, n := range names {
		for _, part := range []string{UsernamePart, PasswordPart, TokenPart} {
			e[LoginVar(n, part)] = "login-of-" + n
		}
	}
	return e
}

func logins() map[string]string {
	return map[string]string{
		"V2V_SRC_LONDON_VC_USERNAME": "lon", "V2V_SRC_LONDON_VC_PASSWORD": secretPW,
		"V2V_SRC_PARIS_VC_USERNAME": "par", "V2V_SRC_PARIS_VC_PASSWORD": secretPW + "-2",
		"V2V_SRC_PARIS_VBR_USERNAME": "svc", "V2V_SRC_PARIS_VBR_PASSWORD": secretPW + "-3",
	}
}

func TestAFileWithTwoVCentersAndAVBRLoads(t *testing.T) {
	s, err := Load(env(withFile(logins())), file("/etc/v2vd-sources.yaml", twoVCentersAndAVBR))
	if err != nil {
		t.Fatal(err)
	}
	all := s.All()
	if len(all) != 3 || all[0].Name != "london-vc" || all[1].Name != "paris-vc" || all[2].Name != "paris-vbr" {
		t.Fatalf("%+v", all)
	}
	paris, ok := s.Get("paris-vc")
	if !ok || paris.Kind != VCenter || paris.Address != "https://vc-paris.example.com" || paris.IP != "10.40.0.7" || paris.Default || paris.Legacy || paris.State != Active {
		t.Fatalf("%+v", paris)
	}
	if london, _ := s.Get("london-vc"); !london.Default || london.Certificate() != "pinned" {
		t.Fatalf("%+v", london)
	}
	vbr, _ := s.Get("paris-vbr")
	if !vbr.Default || vbr.Certificate() != "not checked" || vbr.Address != "https://10.40.0.20:9419" {
		t.Fatalf("one VBR source is the default of its kind: %+v", vbr)
	}
	if got := s.OfKind(VCenter); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if len(s.OfKind(HyperV)) != 0 {
		t.Fatal("no Hyper-V source")
	}
	if _, ok := s.Get("nope"); ok {
		t.Fatal("unknown name found")
	}
	if w := strings.Join(s.Warnings(), "\n"); !strings.Contains(w, "paris-vbr") || !strings.Contains(w, "not check") {
		t.Fatalf("no warning for the source that does not check its certificate: %q", w)
	}
}

func TestLegacyVariablesBecomeSourcesNamedForTheirKindFirstInTheList(t *testing.T) {
	e := legacyVCenter()
	e["VBR_URL"], e["VBR_USERNAME"], e["VBR_PASSWORD"], e["VBR_CA_FILE"] = " https://vbr.example:9419 ", "svc", secretPW, "/ca.pem"
	e["HYPERV_URL"], e["HYPERV_USERNAME"], e["HYPERV_PASSWORD"], e["HYPERV_SHARE"] = "https://hv.example:5986/wsman", "a", secretPW, `\\hv.example\VMShare`
	e["OCPV_API_URL"], e["OCPV_TOKEN"] = "https://api.sno.example:6443/", secretToken
	s, err := Load(env(withLogins(withFile(e), "extra-vc")), file("/etc/v2vd-sources.yaml", "sources:\n  - {name: extra-vc, kind: vcenter, url: vc2.example, thumbprint: AA}\n"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, src := range s.All() {
		names = append(names, src.Name)
	}
	if strings.Join(names, ",") != "vcenter,vbr,hyperv,ocpv,extra-vc" {
		t.Fatalf("%v", names)
	}
	vc, _ := s.Get("vcenter")
	if vc.URL != "vc.example" || vc.Address != "https://vc.example" || !vc.Legacy || !vc.Default || vc.Thumbprint != thumb {
		t.Fatalf("%+v", vc)
	}
	if extra, _ := s.Get("extra-vc"); extra.Default {
		t.Fatal("the legacy vCenter counts as marked, so the file's second vCenter is not the default")
	}
	vbr, _ := s.Get("vbr")
	if vbr.URL != "https://vbr.example:9419" || vbr.CAFile != "/ca.pem" || vbr.Certificate() != "ca" {
		t.Fatalf("%+v", vbr)
	}
	oc, _ := s.Get("ocpv")
	if oc.URL != "https://api.sno.example:6443" || oc.Kind != OCPV {
		t.Fatalf("%+v", oc)
	}
	if hv, _ := s.Get("hyperv"); hv.Share != `\\hv.example\VMShare` || hv.Kind != HyperV {
		t.Fatalf("%+v", hv)
	}
}

func TestNoFileVariableReadsNoFile(t *testing.T) {
	s, err := Load(env(legacyVCenter()), noFile)
	if err != nil || len(s.All()) != 1 {
		t.Fatalf("%v %+v", err, s)
	}
}

// Every fault of spec 3.2 is listed in one error, naming the source and the setting, never a value.
func TestEveryFaultIsListedInOneErrorWithNoValue(t *testing.T) {
	body := `sources:
  - name: Bad_Name
    kind: vcenter
    url: https://bad.example/sdk
    thumbprint: ` + thumb + `
  - name: vcenter
    kind: vbr
    url: https://vbr.example
  - name: twice
    kind: vbr
    url: https://vbr1.example
  - name: twice
    kind: vbr
    url: https://vbr2.example
  - name: mystery
    kind: esxi
    url: https://esx.example
  - name: no-thumb
    kind: vcenter
    url: https://nothumb.example
  - name: no-url
    kind: ocpv
  - name: no-share
    kind: hyperv
    url: https://hv.example:5986/wsman
  - name: both-tls
    kind: ocpv
    url: https://api.example:6443
    caPem: "-----BEGIN CERTIFICATE-----\nMIIB` + secretToken + `\n-----END CERTIFICATE-----\n"
    insecureTls: true
  - name: dflt-a
    kind: hyperv
    url: https://hv1.example:5986/wsman
    share: '\\hv1\s'
    default: true
  - name: dflt-b
    kind: hyperv
    url: https://hv2.example:5986/wsman
    share: '\\hv2\s'
    default: true
  - name: bad-ip
    kind: vcenter
    url: https://ip.example/sdk
    thumbprint: AA
    ip: ten.dot.` + secretPW + `
`
	e := withFile(map[string]string{"V2V_SRC_TWICE_PASSWORD": secretPW, "V2V_SRC_BOTH_TLS_TOKEN": secretToken})
	_, err := Load(env(e), file("/etc/v2vd-sources.yaml", body))
	if err == nil {
		t.Fatal("want error")
	}
	text := err.Error()
	for _, want := range []string{
		"source 1", "name", // the invalid name, by its place in the file
		"vcenter", "kept for", // the reserved name
		"twice", "more than one source", // the name used twice
		"mystery", "kind", // the unknown kind
		"no-thumb", "thumbprint", // a required setting
		"no-url", "url", // a required setting
		"no-share", "share", // a required setting
		"both-tls", "caPem", "insecureTls", // both certificate settings
		"dflt-a", "dflt-b", "default", // two defaults of one kind
		"bad-ip", "ip", // an unreadable setting
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the error does not say %q:\n%s", want, text)
		}
	}
	for _, secret := range []string{secretPW, secretToken, thumb, "Bad_Name", "esxi"} {
		if strings.Contains(text, secret) {
			t.Errorf("the error shows the value %q:\n%s", secret, text)
		}
	}
	if code := help.CodeOf(err); code == "" {
		t.Fatalf("no code: %v", err)
	}
	if n := strings.Count(text, "\n") + 1; n < 10 {
		t.Fatalf("want every fault on its own line, got %d lines:\n%s", n, text)
	}
}

func TestAFileThatDoesNotParseNamesTheLineNotTheValue(t *testing.T) {
	for name, body := range map[string]string{
		"wrong type":    "sources:\n  - name: a\n    kind: vbr\n    url: https://vbr.example\n    insecureTls: " + secretPW + "\n",
		"unknown field": "sources:\n  - name: a\n    kind: vbr\n    url: https://vbr.example\n    password: " + secretPW + "\n",
		"not yaml":      "sources: [\n  " + secretPW + ": {\n",
	} {
		_, err := Load(env(withFile(map[string]string{})), file("/etc/v2vd-sources.yaml", body))
		if help.CodeOf(err) != "sources-file-invalid" || !strings.Contains(err.Error(), "/etc/v2vd-sources.yaml") || strings.Contains(err.Error(), secretPW) {
			t.Errorf("%s: %v", name, err)
		}
		if name != "not yaml" && !strings.Contains(err.Error(), "line 5") {
			t.Errorf("%s: no line: %v", name, err)
		}
	}
}

func TestAFileThatCannotBeReadIsAFaultNamingThePath(t *testing.T) {
	_, err := Load(env(withFile(legacyVCenter())), file("/elsewhere", ""))
	if help.CodeOf(err) != "sources-file-unreadable" || !strings.Contains(err.Error(), "/etc/v2vd-sources.yaml") {
		t.Fatalf("%v", err)
	}
}

func TestAFileWithNoSourcesAndNoLegacyGroupIsTodaysNoSourceError(t *testing.T) {
	for _, body := range []string{"", "sources: []\n"} {
		_, err := Load(env(withFile(map[string]string{})), file("/etc/v2vd-sources.yaml", body))
		if help.CodeOf(err) != "no-source-configured" {
			t.Fatalf("%q: %v", body, err)
		}
		_, legacy := Load(env(map[string]string{}), noFile)
		if err.Error() != legacy.Error() {
			t.Fatalf("%q:\n%v\n%v", body, err, legacy)
		}
	}
}

func TestTheLegacyVCenterAndAFileVCenterMarkedDefaultAreTwoDefaults(t *testing.T) {
	_, err := Load(env(withFile(legacyVCenter())), file("/etc/v2vd-sources.yaml", "sources:\n  - {name: lon, kind: vcenter, url: lon.example, thumbprint: AA, default: true}\n"))
	if err == nil || !strings.Contains(err.Error(), "lon") || !strings.Contains(err.Error(), "vcenter") || strings.Contains(err.Error(), thumb) {
		t.Fatalf("%v", err)
	}
}

func TestTwoSourcesOfOneKindWithNoDefaultLoadWithNoDefault(t *testing.T) {
	s, err := Load(env(withLogins(withFile(map[string]string{}), "a", "b")), file("/etc/v2vd-sources.yaml",
		"sources:\n  - {name: a, kind: vbr, url: https://a.example}\n  - {name: b, kind: vbr, url: https://b.example}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range s.All() {
		if src.Default {
			t.Fatalf("%+v", src)
		}
	}
	if _, ok := s.Default(VBR); ok {
		t.Fatal("no default")
	}
}

// Two names for one address load, with a warning: they are one server and share its limits.
func TestTwoNamesForOneAddressIsAWarningNotAFault(t *testing.T) {
	e := withLogins(withFile(legacyVCenter()), "lab-b")
	s, err := Load(env(e), file("/etc/v2vd-sources.yaml", "sources:\n  - {name: lab-b, kind: vcenter, url: 'https://VC.example:443/sdk', thumbprint: AA}\n"))
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(s.Warnings(), "\n")
	if !strings.Contains(w, "vcenter") || !strings.Contains(w, "lab-b") || strings.Contains(w, thumb) {
		t.Fatalf("%q", w)
	}
}

// A host name has one address on one machine, so two pins of one host name to two addresses are refused.
func TestTwoPinsOfOneHostNameToTwoAddressesAreRefused(t *testing.T) {
	body := "sources:\n  - {name: a, kind: vcenter, url: 'https://vc.example/sdk', thumbprint: AA, ip: 10.0.0.1}\n" +
		"  - {name: b, kind: vcenter, url: 'https://vc.example:8443/sdk', thumbprint: AA, ip: 10.0.0.2}\n"
	_, err := Load(env(withLogins(withFile(map[string]string{}), "a", "b")), file("/etc/v2vd-sources.yaml", body))
	if err == nil || !strings.Contains(err.Error(), "a") || !strings.Contains(err.Error(), "b") || strings.Contains(err.Error(), "10.0.0.") {
		t.Fatalf("%v", err)
	}
	same := "sources:\n  - {name: a, kind: vcenter, url: 'https://vc.example/sdk', thumbprint: AA, ip: 10.0.0.1}\n" +
		"  - {name: b, kind: vcenter, url: 'https://vc.example:8443/sdk', thumbprint: AA, ip: 10.0.0.1}\n"
	if _, err := Load(env(withLogins(withFile(map[string]string{}), "a", "b")), file("/etc/v2vd-sources.yaml", same)); err != nil {
		t.Fatalf("one host name pinned twice to one address: %v", err)
	}
}

func TestLegacyFaultsKeepTheirMessagesAndCodes(t *testing.T) {
	_, err := Load(env(map[string]string{"GOVC_URL": "vc.example", "VBR_URL": "https://vbr.example", "VBR_PASSWORD": secretPW}), noFile)
	want := "the vCenter settings are incomplete; set GOVC_USERNAME, GOVC_PASSWORD, GOVC_THUMBPRINT\nthe VBR settings are incomplete; set VBR_USERNAME"
	if err == nil || err.Error() != want || help.CodeOf(err) != "vcenter-settings-incomplete" {
		t.Fatalf("%v", err)
	}
}

func TestAddressIsLowerCaseSchemeHostAndPortWithNoLoginOrPath(t *testing.T) {
	for raw, want := range map[string]string{
		"vc.example":                         "https://vc.example",
		"https://VC.Example:443/sdk":         "https://vc.example",
		"HTTPS://vc.example:8443/sdk?x=1":    "https://vc.example:8443",
		"http://vc.example:80":               "http://vc.example",
		"https://admin:p/w#x@vc.example/sdk": "https://vc.example",
		"admin:s3cret@vc.example:9443":       "https://vc.example:9443",
		"https://10.40.0.20:9419":            "https://10.40.0.20:9419",
		"https://[fd00::1]:443/":             "https://[fd00::1]",
		"":                                   "",
	} {
		if got := NormalizeAddress(raw); got != want {
			t.Errorf("%q: got %q, want %q", raw, got, want)
		}
	}
}

func TestKindOfPlan(t *testing.T) {
	for planSource, want := range map[string]Kind{"": VCenter, "vsphere": VCenter, "veeam": VBR, "hyperv": HyperV, "ocpv": OCPV} {
		if got, ok := KindOfPlan(planSource); !ok || got != want {
			t.Errorf("%q: %q %v", planSource, got, ok)
		}
	}
	if _, ok := KindOfPlan("ova"); ok {
		t.Fatal("an OVA plan has no source kind")
	}
	if _, ok := KindOfPlan("esxi"); ok {
		t.Fatal("unknown")
	}
}

func TestEnvAnswersTheLegacyNamesFromANamedSourceAndPassesOthersThrough(t *testing.T) {
	e := withFile(logins())
	for k, v := range legacyVCenter() {
		e[k] = v
	}
	e["VBR_URL"], e["VBR_USERNAME"], e["VBR_PASSWORD"], e["VBR_CA_FILE"] = "https://legacy-vbr.example", "legacy", "legacy-vbr-pw", "/legacy-ca.pem"
	e["IC_API_KEY"] = "key"
	body := strings.Replace(twoVCentersAndAVBR, "    default: true\n", "", 1)
	s, err := Load(env(e), file("/etc/v2vd-sources.yaml", body))
	if err != nil {
		t.Fatal(err)
	}
	base := env(e)
	paris := s.Env("paris-vc", base)
	for name, want := range map[string]string{
		"GOVC_URL": "https://VC-Paris.example.com:443/sdk", "GOVC_USERNAME": "par", "GOVC_PASSWORD": secretPW + "-2", "GOVC_THUMBPRINT": "12:34",
		"IC_API_KEY": "key", "VBR_URL": "https://legacy-vbr.example", "V2V_SRC_LONDON_VC_PASSWORD": "", "GOVC_DATACENTER": "",
	} {
		if got := paris(name); got != want {
			t.Errorf("paris-vc %s = %q, want %q", name, got, want)
		}
	}
	vbr := s.Env("paris-vbr", base)
	for name, want := range map[string]string{
		"VBR_URL": "https://10.40.0.20:9419", "VBR_USERNAME": "svc", "VBR_PASSWORD": secretPW + "-3", "VBR_INSECURE_TLS": "true",
		// the legacy VBR's certificate file never reaches another VBR source
		"VBR_CA_FILE": "", "GOVC_URL": "vc.example",
	} {
		if got := vbr(name); got != want {
			t.Errorf("paris-vbr %s = %q, want %q", name, got, want)
		}
	}
	legacy := s.Env("vcenter", base)
	for _, name := range []string{"GOVC_URL", "GOVC_PASSWORD", "VBR_CA_FILE", "IC_API_KEY"} {
		if legacy(name) != base(name) {
			t.Errorf("the legacy view changes %s", name)
		}
	}
	unknown := s.Env("gone", base)
	for _, name := range []string{"GOVC_URL", "GOVC_PASSWORD", "VBR_PASSWORD", "HYPERV_PASSWORD", "OCPV_TOKEN"} {
		if unknown(name) != "" {
			t.Errorf("an unknown source's view answers %s", name)
		}
	}
	if unknown("IC_API_KEY") != "key" {
		t.Error("an unknown source's view must still pass other names through")
	}
}

func TestEnvOfAHyperVAndAnOpenShiftSource(t *testing.T) {
	body := `sources:
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
    smbNoEncryption: true
  - name: oc-a
    kind: ocpv
    url: https://api.a.example:6443
    caPem: |
      -----BEGIN CERTIFICATE-----
      MIIBszCCAVmgAwIBAgIU
      -----END CERTIFICATE-----
`
	e := withFile(map[string]string{"V2V_SRC_HV_A_USERNAME": "Administrator", "V2V_SRC_HV_A_PASSWORD": secretPW, "V2V_SRC_OC_A_TOKEN": secretToken,
		"OCPV_API_URL": "https://api.legacy.example:6443", "OCPV_TOKEN": "legacy-token", "OCPV_CA_FILE": "/legacy.pem",
		"HYPERV_URL": "https://hv.legacy.example:5986/wsman", "HYPERV_USERNAME": "legacy", "HYPERV_PASSWORD": "legacy-pw", "HYPERV_SHARE": `\\hv.legacy\s`, "HYPERV_INSECURE_TLS": "true"})
	s, err := Load(env(e), file("/etc/v2vd-sources.yaml", body))
	if err != nil {
		t.Fatal(err)
	}
	hv := s.Env("hv-a", env(e))
	for name, want := range map[string]string{"HYPERV_URL": "https://hv-a.example:5986/wsman", "HYPERV_USERNAME": "Administrator", "HYPERV_PASSWORD": secretPW,
		"HYPERV_SHARE": `\\hv-a\VMs`, "HYPERV_SMB_NO_ENCRYPTION": "true", "HYPERV_INSECURE_TLS": "", "HYPERV_CA_FILE": ""} {
		if got := hv(name); got != want {
			t.Errorf("hv-a %s = %q, want %q", name, got, want)
		}
	}
	oc := s.Env("oc-a", env(e))
	for name, want := range map[string]string{"OCPV_API_URL": "https://api.a.example:6443", "OCPV_TOKEN": secretToken, "OCPV_INSECURE_TLS": "",
		// caPem has no legacy name yet: the view gives no certificate file, so the system authorities are used, never the legacy file
		"OCPV_CA_FILE": ""} {
		if got := oc(name); got != want {
			t.Errorf("oc-a %s = %q, want %q", name, got, want)
		}
	}
	if src, _ := s.Get("oc-a"); src.Certificate() != "ca" || !strings.Contains(src.CAPEM, "BEGIN CERTIFICATE") {
		t.Fatalf("%+v", src)
	}
}

func TestNoLoginIsKeptOnTheSourceItself(t *testing.T) {
	s, err := Load(env(withFile(logins())), file("/etc/v2vd-sources.yaml", twoVCentersAndAVBR))
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range s.All() {
		if strings.Contains(strings.ToLower(fmtSource(src)), "do-not-print") {
			t.Fatalf("the source holds a login: %+v", src)
		}
	}
}

func TestHolderGivesOneSnapshotUntilSwapped(t *testing.T) {
	a, _ := Load(env(legacyVCenter()), noFile)
	b, _ := Load(env(withFile(logins())), file("/etc/v2vd-sources.yaml", twoVCentersAndAVBR))
	h := NewHolder(a)
	snap := h.Current()
	h.Swap(b)
	if snap != a || len(snap.All()) != 1 {
		t.Fatal("a snapshot changed under its holder")
	}
	if h.Current() != b {
		t.Fatal("the swap did not take")
	}
	var nilHolder *Holder
	if nilHolder.Current() != nil {
		t.Fatal("a nil holder holds no set")
	}
}

func fmtSource(s Source) string { return fmt.Sprintf("%+v", s) }

func TestLoginVarIsTheNameInUpperCaseWithHyphensAsUnderscores(t *testing.T) {
	if got := LoginVar("london-vc", PasswordPart); got != "V2V_SRC_LONDON_VC_PASSWORD" {
		t.Fatal(got)
	}
}

func TestAFileWithAFaultIsNotAlsoReportedAsNoSource(t *testing.T) {
	for _, body := range []string{"sources: [\n", "sources:\n  - {name: Bad, kind: vbr, url: x}\n"} {
		_, err := Load(env(withFile(map[string]string{})), file("/etc/v2vd-sources.yaml", body))
		if err == nil || strings.Contains(err.Error(), "no source to move from") {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// A url that carries a login is refused for every kind, naming the source and the setting, never the login.
func TestAURLWithALoginIsRefusedForEveryKind(t *testing.T) {
	body := "sources:\n" +
		"  - {name: a, kind: vcenter, url: 'https://admin:" + secretPW + "@vc.example/sdk', thumbprint: AA}\n" +
		"  - {name: b, kind: vbr, url: 'svc:" + secretPW + "@vbr.example:9419'}\n" +
		"  - {name: c, kind: hyperv, url: 'https://u:" + secretPW + "@hv.example:5986/wsman', share: '\\\\hv\\s'}\n" +
		"  - {name: d, kind: ocpv, url: 'https://" + secretToken + "@api.example:6443'}\n"
	_, err := Load(env(withFile(map[string]string{})), file("/etc/v2vd-sources.yaml", body))
	if err == nil {
		t.Fatal("want error")
	}
	for _, n := range []string{"source a: url", "source b: url", "source c: url", "source d: url"} {
		if !strings.Contains(err.Error(), n) {
			t.Errorf("no %q in %v", n, err)
		}
	}
	if strings.Contains(err.Error(), secretPW) || strings.Contains(err.Error(), secretToken) {
		t.Fatalf("the error shows a login: %v", err)
	}
}

// A file source's login is in the env file, never in the sources file: a source without it is a fault that names the
// source and the variable to set, and never a value.
func TestAFileSourceWithoutItsLoginIsAFaultNamingTheVariable(t *testing.T) {
	body := `sources:
  - name: vc-a
    kind: vcenter
    url: https://vc-a.example/sdk
    thumbprint: AA
  - name: vbr-a
    kind: vbr
    url: https://vbr-a.example:9419
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
  - name: oc-a
    kind: ocpv
    url: https://api.a.example:6443
`
	// vc-a has its user name only, vbr-a its password only, hv-a nothing, oc-a a password but no token
	e := withFile(map[string]string{"V2V_SRC_VC_A_USERNAME": "vc-user", "V2V_SRC_VBR_A_PASSWORD": secretPW, "V2V_SRC_OC_A_PASSWORD": secretToken})
	_, err := Load(env(e), file("/etc/v2vd-sources.yaml", body))
	if err == nil {
		t.Fatal("want an error")
	}
	text := err.Error()
	for _, want := range []string{"V2V_SRC_VC_A_PASSWORD", "V2V_SRC_VBR_A_USERNAME", "V2V_SRC_HV_A_USERNAME", "V2V_SRC_HV_A_PASSWORD", "V2V_SRC_OC_A_TOKEN",
		"vc-a", "vbr-a", "hv-a", "oc-a"} {
		if !strings.Contains(text, want) {
			t.Errorf("the error does not name %s:\n%s", want, text)
		}
	}
	for _, notWanted := range []string{"V2V_SRC_VC_A_USERNAME", "V2V_SRC_VBR_A_PASSWORD", "V2V_SRC_OC_A_USERNAME", secretPW, secretToken, "vc-user"} {
		if strings.Contains(text, notWanted) {
			t.Errorf("the error says %s:\n%s", notWanted, text)
		}
	}
	if !hasCode(err, "source-login-missing") {
		t.Errorf("no source-login-missing among %v", err)
	}
}

func hasCode(err error, code string) bool {
	var j interface{ Unwrap() []error }
	if errors.As(err, &j) {
		for _, e := range j.Unwrap() {
			if help.CodeOf(e) == code {
				return true
			}
		}
	}
	return help.CodeOf(err) == code
}

// The legacy groups keep today's rule: their missing login is named by the group's own check, as before.
func TestALegacySourceWithoutItsLoginKeepsTodaysError(t *testing.T) {
	e := legacyVCenter()
	delete(e, "GOVC_PASSWORD")
	_, err := Load(env(e), noFile)
	if help.CodeOf(err) != "vcenter-settings-incomplete" || hasCode(err, "source-login-missing") {
		t.Fatalf("%v", err)
	}
}

// Secrets is every password and token of every source, the legacy ones and each file source's, for the secret filters.
// User names are not secret, as the legacy filters have never hidden them.
func TestSecretsAreEveryPasswordAndTokenOfEverySource(t *testing.T) {
	body := `sources:
  - name: vc-a
    kind: vcenter
    url: https://vc-a.example/sdk
    thumbprint: AA
  - name: vbr-a
    kind: vbr
    url: https://vbr-a.example:9419
  - name: hv-a
    kind: hyperv
    url: https://hv-a.example:5986/wsman
    share: '\\hv-a\VMs'
  - name: oc-a
    kind: ocpv
    url: https://api.a.example:6443
`
	e := withFile(legacyVCenter())
	for k, v := range map[string]string{"V2V_SRC_VC_A_USERNAME": "vc-user", "V2V_SRC_VC_A_PASSWORD": "vc-a-pw", "V2V_SRC_VBR_A_USERNAME": "vbr-user",
		"V2V_SRC_VBR_A_PASSWORD": "vbr-a-pw", "V2V_SRC_HV_A_USERNAME": "hv-user", "V2V_SRC_HV_A_PASSWORD": "hv-a-pw", "V2V_SRC_OC_A_TOKEN": "oc-a-token",
		"OCPV_API_URL": "https://api.legacy.example:6443", "OCPV_TOKEN": "legacy-token"} {
		e[k] = v
	}
	s, err := Load(env(e), file("/etc/v2vd-sources.yaml", body))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(s.Secrets(), "|")
	for _, want := range []string{secretPW, "legacy-token", "vc-a-pw", "vbr-a-pw", "hv-a-pw", "oc-a-token"} {
		if !strings.Contains(got, want) {
			t.Errorf("Secrets lacks %s: %s", want, got)
		}
	}
	for _, notSecret := range []string{"admin", "vc-user", "vbr-user", "hv-user"} {
		for _, v := range s.Secrets() {
			if v == notSecret {
				t.Errorf("Secrets holds the user name %s", notSecret)
			}
		}
	}
	var none *Set
	if none.Secrets() != nil {
		t.Error("no set has no secrets")
	}
}

// SecretsOf finds the same secrets from a getenv alone, and keeps finding them when the sources file has a fault, so a
// filter is never switched off by a mistake in the file.
func TestSecretsOfFindsEverySourcesSecretEvenWhenTheFileHasAFault(t *testing.T) {
	body := `sources:
  - name: vc-a
    kind: vcenter
    url: https://vc-a.example/sdk
    caPem: |
      -----BEGIN CERTIFICATE-----
      name: not-a-source
      -----END CERTIFICATE-----
  - kind: ocpv
    name: oc-a
  - name: Bad_Name
    kind: vbr
`
	e := withFile(map[string]string{"GOVC_PASSWORD": secretPW, "GOVC_URL": "https://admin:url-pw@vc.example/sdk", "VBR_PASSWORD": "legacy-vbr-pw",
		"HYPERV_PASSWORD": "legacy-hv-pw", "OCPV_TOKEN": "legacy-token", "V2V_SRC_VC_A_PASSWORD": "vc-a-pw", "V2V_SRC_OC_A_TOKEN": "oc-a-token",
		"V2V_SRC_NOT_A_SOURCE_PASSWORD": "not-listed"})
	got := strings.Join(SecretsOf(env(e), file("/etc/v2vd-sources.yaml", body)), "|")
	for _, want := range []string{secretPW, "url-pw", "legacy-vbr-pw", "legacy-hv-pw", "legacy-token", "vc-a-pw", "oc-a-token"} {
		if !strings.Contains(got, want) {
			t.Errorf("SecretsOf lacks %s: %s", want, got)
		}
	}
	if strings.Contains(got, "not-listed") {
		t.Errorf("a line inside a certificate was taken for a source: %s", got)
	}
	if got := SecretsOf(env(map[string]string{"V2V_SOURCES_FILE": "/nowhere"}), noFile); len(got) != 0 {
		t.Errorf("an unreadable file and no variable give %q", got)
	}
}

// IsLoginSecret says which variables of a settings file hold a file source's password or token.
func TestIsLoginSecretKnowsTheFamily(t *testing.T) {
	for name, want := range map[string]bool{"V2V_SRC_LONDON_VC_PASSWORD": true, "V2V_SRC_OC_A_TOKEN": true, "V2V_SRC_2ND_PASSWORD": true,
		"V2V_SRC_LONDON_VC_USERNAME": false, "V2V_SRC__PASSWORD": false, "GOVC_PASSWORD": false, "V2V_SOURCES_FILE": false} {
		if IsLoginSecret(name) != want {
			t.Errorf("IsLoginSecret(%s) = %v", name, !want)
		}
	}
}

// A source whose url does not start with https:// is refused, for every kind, as a fault that names the source and the
// setting and never the value.
func TestAFileSourceWithANonHTTPSURLIsRefusedForEveryKind(t *testing.T) {
	cases := map[string]string{
		"vcenter": "{name: a-src, kind: vcenter, url: 'http://secret-host.example/sdk', thumbprint: AB}",
		"vbr":     "{name: a-src, kind: vbr, url: 'http://secret-host.example:9419'}",
		"hyperv":  "{name: a-src, kind: hyperv, url: 'http://secret-host.example:5985/wsman', share: '\\\\h\\v'}",
		"ocpv":    "{name: a-src, kind: ocpv, url: 'ftp://secret-host.example:6443'}",
	}
	for kind, entry := range cases {
		t.Run(kind, func(t *testing.T) {
			_, err := Load(env(withFile(withLogins(map[string]string{}, "a-src"))), file("/etc/v2vd-sources.yaml", "sources:\n  - "+entry+"\n"))
			if err == nil {
				t.Fatal("a url that is not https loaded")
			}
			msg := err.Error()
			if !strings.Contains(msg, "a-src") || !strings.Contains(msg, "url") || !strings.Contains(msg, "https://") || strings.Contains(msg, "secret-host") {
				t.Fatalf("%s", msg)
			}
		})
	}
}

// A url with no scheme is still read as https, as the legacy variables read it.
func TestAFileSourceWithNoSchemeStillLoads(t *testing.T) {
	_, err := Load(env(withFile(withLogins(map[string]string{}, "a-src"))),
		file("/etc/v2vd-sources.yaml", "sources:\n  - {name: a-src, kind: vcenter, url: 'vc.example.com', thumbprint: AB}\n"))
	if err != nil {
		t.Fatal(err)
	}
}

// The legacy vCenter variable has never been refused for its scheme; it stays so.
func TestALegacyVCenterURLIsNotCheckedForItsScheme(t *testing.T) {
	e := legacyVCenter()
	e["GOVC_URL"] = "http://vc.example"
	if _, err := Load(env(e), noFile); err != nil {
		t.Fatal(err)
	}
}

func TestCertificateRuleShowsAPin(t *testing.T) {
	for want, s := range map[string]Source{"pinned": {Kind: HyperV, Pinned: true}, "ca": {Kind: HyperV}, "not checked": {Kind: HyperV, InsecureTLS: true}} {
		if got := s.Certificate(); got != want {
			t.Errorf("%+v: %q, want %q", s, got, want)
		}
	}
}
