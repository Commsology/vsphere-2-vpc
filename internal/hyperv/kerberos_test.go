package hyperv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

var krbEnv = with(fullEnv, "HYPERV_AUTH", "kerberos", "HYPERV_USERNAME", "svc-v2v", "HYPERV_KRB_REALM", "corp.example.com",
	"HYPERV_KRB_KDC", "dc1.corp.example.com")

func TestBasicIsTheDefaultSignIn(t *testing.T) {
	cfg, _, err := ConfigFromEnv(env(fullEnv))
	if err != nil || cfg.Auth != "basic" || cfg.Kerberos() {
		t.Fatalf("%+v %v", cfg, err)
	}
	cfg, _, err = ConfigFromEnv(env(with(fullEnv, "HYPERV_AUTH", "BASIC")))
	if err != nil || cfg.Auth != "basic" {
		t.Fatalf("%+v %v", cfg, err)
	}
}

func TestAuthAloneDoesNotTurnHyperVOn(t *testing.T) {
	_, set, err := ConfigFromEnv(env(map[string]string{"HYPERV_AUTH": "kerberos"}))
	if set || err != nil {
		t.Fatalf("set %v err %v", set, err)
	}
}

func TestConfigFromEnvReadsKerberos(t *testing.T) {
	cfg, set, err := ConfigFromEnv(env(krbEnv))
	if !set || err != nil {
		t.Fatalf("%v %v", set, err)
	}
	if !cfg.Kerberos() || cfg.KrbRealm != "CORP.EXAMPLE.COM" || cfg.KrbKDC != "dc1.corp.example.com" || cfg.Username != "svc-v2v" {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigFromEnvReadsTheHostAddress(t *testing.T) {
	for _, addr := range []string{"10.250.108.70", " 10.250.108.70 ", "fd00::1"} {
		cfg, _, err := ConfigFromEnv(env(with(krbEnv, "HYPERV_HOST_ADDR", addr)))
		if err != nil || cfg.HostAddr != strings.TrimSpace(addr) {
			t.Errorf("%q: %+v %v", addr, cfg, err)
		}
	}
	cfg, _, err := ConfigFromEnv(env(krbEnv))
	if err != nil || cfg.HostAddr != "" {
		t.Errorf("the address is optional: %+v %v", cfg, err)
	}
}

func TestHostAddrAloneDoesNotTurnHyperVOnButCountsAsASetting(t *testing.T) {
	_, set, err := ConfigFromEnv(env(map[string]string{"HYPERV_HOST_ADDR": "10.1.1.1"}))
	if !set || help.CodeOf(err) != "hyperv-settings-incomplete" {
		t.Fatalf("set %v err %v", set, err)
	}
}

func TestKerberosRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		code string
	}{
		"unknown method":             {with(fullEnv, "HYPERV_AUTH", "ntlm"), "hyperv-auth-invalid"},
		"no realm":                   {with(krbEnv, "HYPERV_KRB_REALM", ""), "hyperv-kerberos-settings-incomplete"},
		"no kdc":                     {with(krbEnv, "HYPERV_KRB_KDC", ""), "hyperv-kerberos-settings-incomplete"},
		"realm with space":           {with(krbEnv, "HYPERV_KRB_REALM", "corp example"), "hyperv-kerberos-settings-invalid"},
		"kdc with newline":           {with(krbEnv, "HYPERV_KRB_KDC", "dc1\n[realms]"), "hyperv-kerberos-settings-invalid"},
		"kdc bad port":               {with(krbEnv, "HYPERV_KRB_KDC", "dc1:99999"), "hyperv-kerberos-settings-invalid"},
		"realm with basic":           {with(fullEnv, "HYPERV_KRB_REALM", "CORP"), "hyperv-kerberos-settings-unused"},
		"kdc with basic":             {with(fullEnv, "HYPERV_AUTH", "basic", "HYPERV_KRB_KDC", "dc1"), "hyperv-kerberos-settings-unused"},
		"user with realm":            {with(krbEnv, "HYPERV_USERNAME", "svc@corp.example.com"), "hyperv-kerberos-username-invalid"},
		"user with domain":           {with(krbEnv, "HYPERV_USERNAME", `CORP\svc`), "hyperv-kerberos-username-invalid"},
		"url is an ip":               {with(krbEnv, "HYPERV_URL", "https://10.250.108.70:5986/wsman"), "hyperv-kerberos-needs-name"},
		"share is an ip":             {with(krbEnv, "HYPERV_SHARE", `\\10.250.108.70\VMShare`), "hyperv-kerberos-needs-name"},
		"share is an ipv6":           {with(krbEnv, "HYPERV_SHARE", `\\fd00::1\VMShare`), "hyperv-kerberos-needs-name"},
		"url host not a fqdn":        {with(krbEnv, "HYPERV_URL", "https://hv:5986/wsman"), ""},
		"host addr is a name":        {with(krbEnv, "HYPERV_HOST_ADDR", "hv.corp.example.com"), "hyperv-kerberos-settings-invalid"},
		"host addr with port":        {with(krbEnv, "HYPERV_HOST_ADDR", "10.250.108.70:445"), "hyperv-kerberos-settings-invalid"},
		"host addr with basic":       {with(fullEnv, "HYPERV_HOST_ADDR", "10.250.108.70"), "hyperv-host-addr-unused"},
		"host addr with basic alone": {with(fullEnv, "HYPERV_AUTH", "basic", "HYPERV_HOST_ADDR", "10.250.108.70"), "hyperv-host-addr-unused"},
	} {
		_, set, err := ConfigFromEnv(env(tc.env))
		if tc.code == "" {
			if err != nil {
				t.Errorf("%s: a short host name is allowed: %v", name, err)
			}
			continue
		}
		if !set || err == nil || help.CodeOf(err) != tc.code {
			t.Errorf("%s: set %v code %q err %v", name, set, help.CodeOf(err), err)
			continue
		}
		if strings.Contains(err.Error(), testPassword) {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
}

func TestKrb5ConfUsesTCPAndNoLookups(t *testing.T) {
	got := Krb5Conf("CORP.EXAMPLE.COM", "dc1.corp.example.com")
	for _, want := range []string{"default_realm = CORP.EXAMPLE.COM", "dns_lookup_kdc = false", "dns_lookup_realm = false",
		"udp_preference_limit = 1", "kdc = dc1.corp.example.com:88"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if !strings.Contains(Krb5Conf("R", "dc:8888"), "kdc = dc:8888") {
		t.Error("an explicit port is kept")
	}
	if strings.Count(got, "[realms]") != 1 {
		t.Errorf("one realm only:\n%s", got)
	}
}

func TestKerberosSignInNeverSendsBasicAndHidesThePassword(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("WWW-Authenticate", "Negotiate")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer s.Close()
	cfg := Config{URL: s.URL + "/wsman", Username: "svc-v2v", Password: testPassword, Share: `\\hv.example\x`, InsecureTLS: true,
		Auth: "kerberos", KrbRealm: "CORP.EXAMPLE.COM", KrbKDC: "127.0.0.1:1"}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.DescribeVM(context.Background(), "web01")
	if err == nil || help.CodeOf(err) != "hyperv-request-failed" {
		t.Fatalf("a KDC that cannot be reached must fail the call: %v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Fatalf("the error shows the password: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range seen {
		if strings.HasPrefix(strings.ToLower(a), "basic") {
			t.Fatalf("Kerberos sign-in sent a Basic header")
		}
	}
}

func TestTheKerberosSettingsFileIsInAPrivateNewFolderAndNeverTrustsAnExistingFile(t *testing.T) {
	realm, kdc := "PLANTED.EXAMPLE.COM", "dc9"
	// a file another user planted where the old name scheme would have looked must not be used
	planted := filepath.Join(os.TempDir(), "v2v-krb5-planted.conf")
	if err := os.WriteFile(planted, []byte("[libdefaults]\n  default_realm = EVIL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(planted)
	p1, err := krb5ConfFile(realm, kdc)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := krb5ConfFile(realm, kdc)
	if err != nil || p1 != p2 {
		t.Fatalf("one file per realm and domain controller: %q %q %v", p1, p2, err)
	}
	b, err := os.ReadFile(p1)
	if err != nil || string(b) != Krb5Conf(realm, kdc) || strings.Contains(string(b), testPassword) {
		t.Fatalf("%v %q", err, b)
	}
	if st, _ := os.Stat(p1); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode())
	}
	if st, err := os.Stat(filepath.Dir(p1)); err != nil || st.Mode().Perm() != 0o700 || filepath.Dir(p1) == os.TempDir() {
		t.Fatalf("the folder must be new and mode 0700: %v %v", st, err)
	}
	other, _ := krb5ConfFile("OTHER", "dc2")
	if other == p1 || filepath.Dir(other) == filepath.Dir(p1) {
		t.Fatal("a different realm must not share the file or folder")
	}
}
