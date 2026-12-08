// Package sources is the one place that knows the places v2vd moves VMs from: the vCenters, VBR servers, Hyper-V hosts,
// OpenShift clusters and Classic accounts. It reads them from the legacy variables (GOVC_*, VBR_*, HYPERV_*, OCPV_*, CLASSIC_*) and from the sources
// file named by V2V_SOURCES_FILE, checks them, and gives the rest of the program a view of one source as the legacy
// variable names, so the code that connects to a source does not change.
package sources

import (
	"bytes"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"

	"gopkg.in/yaml.v3"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hyperv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/ocpv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vbr"
)

// Kind is what a source is.
type Kind string

// The kinds of source. Each is also the name of the source made from its legacy variables.
const (
	VCenter Kind = "vcenter"
	VBR     Kind = "vbr"
	HyperV  Kind = "hyperv"
	OCPV    Kind = "ocpv"
	Classic Kind = "classic"
)

var kinds = []Kind{VCenter, VBR, HyperV, OCPV, Classic}

// State says whether a source takes new work.
type State string

// The states of a source.
const (
	Active   State = "active"
	Removing State = "removing"
)

// FileVar names the variable that holds the path of the sources file.
const FileVar = "V2V_SOURCES_FILE"

// Source is one named connection. It holds no login: logins stay inside the Set, so a Source can be shown or logged.
type Source struct {
	Name string
	Kind Kind
	// URL is the address as configured.
	URL string
	// Address is the identity of the server: the lower-case scheme://host[:port] of URL, with no login, path or default port.
	Address string
	// Default is true for the default source of its kind: the one marked default, the legacy one, or the only one.
	Default bool
	// Legacy is true for a source made from the GOVC_*, VBR_*, HYPERV_* or OCPV_* variables.
	Legacy bool
	State  State

	Thumbprint string
	// IP pins the host name of a vCenter's URL to this address on the control VSI.
	IP string
	// CAPEM is the certificate a file source trusts; CAFile is the file a legacy source names.
	CAPEM       string
	CAFile      string
	InsecureTLS bool
	// Pinned is true for a legacy Hyper-V source that trusts one certificate by its fingerprint (HYPERV_CERT_SHA256).
	Pinned          bool
	Share           string
	SMBNoEncryption bool
	// AllowRescue, for a Classic source, says whether the tool may start a server's rescue system.
	AllowRescue bool
}

// Certificate is the source's certificate rule as the sources list shows it: pinned, ca or not checked.
func (s Source) Certificate() string {
	switch {
	case s.Kind == VCenter || s.Pinned:
		return "pinned"
	case s.InsecureTLS:
		return "not checked"
	}
	return "ca"
}

// Host is the host, and port when it is not the default, of the source's address.
func (s Source) Host() string {
	_, host, _ := strings.Cut(s.Address, "://")
	return host
}

type login struct{ username, password, token string }

// Set is the sources in force. It does not change after Load.
type Set struct {
	list     []Source
	logins   map[string]login
	warnings []string
	// legacyEnv is, for each legacy source, the variables it was loaded from, so its view answers from them and not from
	// the environment v2vd started with: a reload that changes a legacy login reaches new moves.
	legacyEnv map[string]func(string) string
	// kept are logins a reload replaced: the moves that started with them still use them, so the filters hide them.
	kept []string
	// loaded are the secrets SecretsOf finds in the variables the set was loaded from, such as a login written into
	// GOVC_URL, so the filters of a reloaded set hide what the start-time filter hides, by the same function.
	loaded []string
}

// All is every source: the legacy ones first, then the file's, in file order.
func (s *Set) All() []Source { return append([]Source(nil), s.list...) }

// Get is the source with this name.
func (s *Set) Get(name string) (Source, bool) {
	for _, src := range s.list {
		if src.Name == name {
			return src, true
		}
	}
	return Source{}, false
}

// OfKind is every source of a kind, in the order of All.
func (s *Set) OfKind(k Kind) []Source {
	var out []Source
	for _, src := range s.list {
		if src.Kind == k {
			out = append(out, src)
		}
	}
	return out
}

// Default is the default source of a kind, when it has one.
func (s *Set) Default(k Kind) (Source, bool) {
	for _, src := range s.list {
		if src.Kind == k && src.Default {
			return src, true
		}
	}
	return Source{}, false
}

// Warnings are what Load found that does not stop v2vd: names that share an address and sources that do not check
// their certificate. They name sources, never values.
func (s *Set) Warnings() []string { return append([]string(nil), s.warnings...) }

// Secrets is every password and token of every source in the set, the legacy sources' and each file source's, for the
// secret filters. User names are not secret: the filters have never hidden them, and hiding a common one such as
// Administrator would star out ordinary text. No set has none.
func (s *Set) Secrets() []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, src := range s.list {
		lg := s.logins[src.Name]
		for _, v := range []string{lg.password, lg.token} {
			if v != "" {
				out = append(out, v)
			}
		}
	}
	out = append(out, s.loaded...)
	return append(out, s.kept...)
}

// legacySecretNames are the legacy variables that hold a password or a token.
var legacySecretNames = []string{"GOVC_PASSWORD", "VBR_PASSWORD", "HYPERV_PASSWORD", "OCPV_TOKEN", "CLASSIC_API_KEY", "CLASSIC_COS_API_KEY"}

// SecretsOf is every source secret that getenv holds, found without Load, so that a fault in the settings or the sources
// file never switches a filter off: the legacy passwords and token, the user:password text of a GOVC_URL that holds a
// login and its password, and the password and token of each entry of the sources file that has a name, whatever else is
// wrong with it. A file that cannot be read or parsed adds nothing.
func SecretsOf(getenv func(string) string, readFile func(string) ([]byte, error)) []string {
	var out []string
	add := func(v string) {
		if v != "" {
			out = append(out, v)
		}
	}
	for _, n := range legacySecretNames {
		add(getenv(n))
	}
	if text, pw := urlLogin(getenv("GOVC_URL")); pw != "" {
		add(text)
		add(pw)
	}
	path := strings.TrimSpace(getenv(FileVar))
	if path == "" || readFile == nil {
		return out
	}
	b, err := readFile(path)
	if err != nil {
		return out
	}
	var f struct {
		Sources []map[string]any `yaml:"sources"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return out
	}
	for _, entry := range f.Sources {
		name, ok := entry["name"].(string)
		if !ok || strings.TrimSpace(name) == "" {
			continue
		}
		name = strings.TrimSpace(name)
		add(getenv(LoginVar(name, PasswordPart)))
		add(getenv(LoginVar(name, TokenPart)))
	}
	return out
}

var loginSecretVar = regexp.MustCompile(`^` + loginPrefix + `[A-Z0-9][A-Z0-9_]*(` + PasswordPart + `|` + TokenPart + `)$`)

// IsLoginSecret says whether a variable holds a file source's password or token, for a filter that reads a settings file
// whole.
func IsLoginSecret(name string) bool { return loginSecretVar.MatchString(name) }

// urlLogin returns the user:password text of an address that holds a password, and the password. An address that does
// not parse is searched as text: the part between the scheme and the last @, which must hold a colon.
func urlLogin(raw string) (text, pw string) {
	if raw == "" {
		return "", ""
	}
	s := raw
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	if u, err := url.Parse(s); err == nil {
		if u.User == nil {
			return "", ""
		}
		pw, _ = u.User.Password()
		return u.User.String(), pw
	}
	i := strings.Index(s, "://")
	j := strings.LastIndex(s, "@")
	if j <= i+3 {
		return "", ""
	}
	text = s[i+3 : j]
	k := strings.Index(text, ":")
	if k < 0 {
		return "", ""
	}
	return text, text[k+1:]
}

// prefixes are the beginnings of the legacy variable names of each kind.
var prefixes = map[Kind]string{VCenter: "GOVC_", VBR: "VBR_", HyperV: "HYPERV_", OCPV: "OCPV_", Classic: "CLASSIC_"}

// loginPrefix begins the variables that hold a file source's login.
const loginPrefix = "V2V_SRC_"

// Env is the view of the named source: the legacy names of its kind answered from that source, the per-source login
// variables hidden, and every other name read from base. A legacy source's view answers the names of its kind from the
// variables the set was loaded from, and every other name from base. An unknown name gives a view in which every source
// variable is empty, so a source that is gone never falls back to another.
func (s *Set) Env(name string, base func(string) string) func(string) string {
	src, ok := s.Get(name)
	if ok && src.Legacy {
		own := s.legacyEnv[name]
		if own == nil {
			return base
		}
		return func(v string) string {
			if strings.HasPrefix(v, prefixes[src.Kind]) {
				return own(v)
			}
			return base(v)
		}
	}
	lg := s.logins[name]
	return func(v string) string {
		if strings.HasPrefix(v, loginPrefix) {
			return ""
		}
		if !ok {
			for _, k := range kinds {
				if strings.HasPrefix(v, prefixes[k]) {
					return ""
				}
			}
			return base(v)
		}
		if !strings.HasPrefix(v, prefixes[src.Kind]) {
			return base(v)
		}
		return legacyValue(src, lg, v)
	}
}

// legacyValue answers one legacy name of the source's own kind. A name the source has no value for is empty, never the
// legacy source's value. caPem has no legacy name: the clients read a certificate file, so the view names none and the
// system's authorities are used until a file is made for it.
func legacyValue(src Source, lg login, v string) string {
	flag := func(b bool) string {
		if b {
			return "true"
		}
		return ""
	}
	switch v {
	case "GOVC_URL", "VBR_URL", "HYPERV_URL", "OCPV_API_URL":
		return src.URL
	case "GOVC_USERNAME", "VBR_USERNAME", "HYPERV_USERNAME":
		return lg.username
	case "GOVC_PASSWORD", "VBR_PASSWORD", "HYPERV_PASSWORD":
		return lg.password
	case "OCPV_TOKEN", "CLASSIC_API_KEY":
		return lg.token
	case "CLASSIC_ALLOW_RESCUE":
		if src.AllowRescue {
			return "true"
		}
		return "false"
	case "GOVC_THUMBPRINT":
		return src.Thumbprint
	case "VBR_INSECURE_TLS", "HYPERV_INSECURE_TLS", "OCPV_INSECURE_TLS":
		return flag(src.InsecureTLS)
	case "HYPERV_SHARE":
		return src.Share
	case "HYPERV_SMB_NO_ENCRYPTION":
		return flag(src.SMBNoEncryption)
	}
	return ""
}

// The parts of a file source's login, as the ends of its variables' names.
const (
	UsernamePart = "_USERNAME"
	PasswordPart = "_PASSWORD"
	TokenPart    = "_TOKEN"
)

// LoginVar is the variable that holds one part of a file source's login: V2V_SRC_, the name in upper case with hyphens
// as underscores, and the part. Names hold no underscore, so two names never give one variable.
func LoginVar(name, part string) string {
	return loginPrefix + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + part
}

// KindOfPlan is the source kind a plan's source: names. A plan with none is vSphere. An OVA plan has no source kind.
func KindOfPlan(planSource string) (Kind, bool) {
	switch planSource {
	case "", plan.SourceVSphere:
		return VCenter, true
	case plan.SourceVeeam:
		return VBR, true
	case plan.SourceHyperV:
		return HyperV, true
	case plan.SourceOCPV:
		return OCPV, true
	case plan.SourceClassicVSI, plan.SourceClassicBM:
		return Classic, true
	}
	return "", false
}

// NormalizeAddress is the identity of an address: the lower-case scheme://host[:port], with no login, path, query or
// default port. An address with no scheme is https. An empty or unreadable address gives "".
func NormalizeAddress(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	scheme := "https"
	if s, rest, ok := strings.Cut(raw, "://"); ok {
		scheme, raw = strings.ToLower(s), rest
	}
	// A login can hold a '/' or '#' that is not encoded, which would cut the authority short and leave part of the
	// password in the host, so everything up to the last '@' goes first.
	if at := strings.LastIndex(raw, "@"); at >= 0 {
		raw = raw[at+1:]
	}
	u, err := url.Parse(scheme + "://" + raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

// fileSource is one entry of the sources file.
type fileSource struct {
	Name            string `yaml:"name"`
	Kind            string `yaml:"kind"`
	URL             string `yaml:"url"`
	Thumbprint      string `yaml:"thumbprint"`
	IP              string `yaml:"ip"`
	CAPEM           string `yaml:"caPem"`
	InsecureTLS     bool   `yaml:"insecureTls"`
	Share           string `yaml:"share"`
	SMBNoEncryption bool   `yaml:"smbNoEncryption"`
	Default         bool   `yaml:"default"`
	// AllowRescue is read for a Classic source only; it is true unless the file says false.
	AllowRescue *bool `yaml:"allowRescue"`
}

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Load builds the Set from the legacy variables, read through getenv, and the sources file named by V2V_SOURCES_FILE,
// read with readFile. It returns one error joining every fault, each naming the source and the setting, never a value.
// With no file and only legacy variables it gives the errors, and the codes, v2vd gave before sources were named.
func Load(getenv func(string) string, readFile func(string) ([]byte, error)) (*Set, error) {
	set := &Set{logins: map[string]login{}, legacyEnv: map[string]func(string) string{}}
	problems, anyLegacy := legacySources(getenv, set)
	anyFile := false
	if path := strings.TrimSpace(getenv(FileVar)); path != "" {
		var fp []error
		fp, anyFile = fileSources(path, getenv, readFile, set)
		problems = append(problems, fp...)
	}
	if !anyLegacy && !anyFile {
		problems = append(problems, help.Errorf("no-source-configured",
			"GOVC_URL, GOVC_USERNAME, GOVC_PASSWORD and GOVC_THUMBPRINT", "VBR_URL, VBR_USERNAME and VBR_PASSWORD",
			"HYPERV_URL, HYPERV_USERNAME, HYPERV_PASSWORD and HYPERV_SHARE", "OCPV_API_URL and OCPV_TOKEN", "CLASSIC_API_KEY"))
	}
	problems = append(problems, set.settle()...)
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	set.loaded = SecretsOf(getenv, readFile)
	return set, nil
}

// legacySources adds the sources the legacy variables make. A group with some variables set must be complete; each
// kind's own reader names what is missing, with the messages v2vd has always given. anySet says whether any group has a
// variable set, complete or not, which is what decides no-source-configured.
func legacySources(getenv func(string) string, set *Set) (problems []error, anySet bool) {
	govc := []string{"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"}
	var missing []string
	for _, n := range govc {
		if strings.TrimSpace(getenv(n)) == "" {
			missing = append(missing, n)
		}
	}
	anySet = len(missing) < len(govc)
	switch {
	case len(missing) == 0:
		u := strings.TrimSpace(getenv("GOVC_URL"))
		set.list = append(set.list, Source{Name: string(VCenter), Kind: VCenter, URL: u, Address: NormalizeAddress(u), Legacy: true,
			Thumbprint: strings.TrimSpace(getenv("GOVC_THUMBPRINT"))})
		set.logins[string(VCenter)] = login{username: getenv("GOVC_USERNAME"), password: getenv("GOVC_PASSWORD")}
		set.legacyEnv[string(VCenter)] = getenv
	case len(missing) < len(govc):
		problems = append(problems, help.Errorf("vcenter-settings-incomplete", strings.Join(missing, ", ")))
	}
	vb, ok, err := vbr.ConfigFromEnv(getenv)
	anySet = anySet || ok
	if err != nil {
		problems = append(problems, err)
	} else if ok {
		set.list = append(set.list, Source{Name: string(VBR), Kind: VBR, URL: vb.BaseURL, Address: NormalizeAddress(vb.BaseURL), Legacy: true,
			CAFile: vb.CAFile, InsecureTLS: vb.InsecureTLS})
		set.logins[string(VBR)] = login{username: vb.Username, password: vb.Password}
		set.legacyEnv[string(VBR)] = getenv
	}
	hv, ok, err := hyperv.ConfigFromEnv(getenv)
	anySet = anySet || ok
	if err != nil {
		problems = append(problems, err)
	} else if ok {
		set.list = append(set.list, Source{Name: string(HyperV), Kind: HyperV, URL: hv.URL, Address: NormalizeAddress(hv.URL), Legacy: true,
			CAFile: hv.CAFile, InsecureTLS: hv.InsecureTLS, Pinned: hv.CertSHA256 != "", Share: hv.Share, SMBNoEncryption: hv.NoSMBEncryption})
		set.logins[string(HyperV)] = login{username: hv.Username, password: hv.Password}
		set.legacyEnv[string(HyperV)] = getenv
	}
	oc, ok, err := ocpv.ConfigFromEnv(getenv)
	anySet = anySet || ok
	if err != nil {
		problems = append(problems, err)
	} else if ok {
		set.list = append(set.list, Source{Name: string(OCPV), Kind: OCPV, URL: oc.URL, Address: NormalizeAddress(oc.URL), Legacy: true,
			CAFile: oc.CAFile, InsecureTLS: oc.InsecureTLS})
		set.logins[string(OCPV)] = login{token: oc.Token}
		set.legacyEnv[string(OCPV)] = getenv
	}
	cl, ok, err := classic.ConfigFromEnv(getenv)
	anySet = anySet || ok
	if err != nil {
		problems = append(problems, err)
	} else if ok {
		set.list = append(set.list, Source{Name: string(Classic), Kind: Classic, URL: cl.URL, Address: NormalizeAddress(cl.URL), Legacy: true,
			AllowRescue: cl.AllowRescue})
		set.logins[string(Classic)] = login{token: cl.APIKey}
		set.legacyEnv[string(Classic)] = getenv
	}
	return problems, anySet
}

var yamlLine = regexp.MustCompile(`line (\d+)`)

// fileSources adds the sources of the file. A parse error from the YAML reader can quote a value, so only its line is
// kept. listed is false only for a file that was read and lists no source, so a file that has a fault is not also
// reported as no source at all.
func fileSources(path string, getenv func(string) string, readFile func(string) ([]byte, error), set *Set) (problems []error, listed bool) {
	b, err := readFile(path)
	if err != nil {
		return []error{help.Errorf("sources-file-unreadable", path, err)}, true
	}
	var f struct {
		Sources []fileSource `yaml:"sources"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		where := ""
		if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
			where = " at line " + m[1]
		}
		return []error{help.Errorf("sources-file-invalid", path, where)}, true
	}
	for i, fs := range f.Sources {
		n := i + 1
		name := strings.TrimSpace(fs.Name)
		if !validName.MatchString(name) {
			problems = append(problems, help.Errorf("source-name-invalid", n))
			continue
		}
		if isKind(name) {
			problems = append(problems, help.Errorf("source-name-reserved", n, name))
			continue
		}
		kind := Kind(strings.TrimSpace(fs.Kind))
		if !isKind(string(kind)) {
			problems = append(problems, help.Errorf("source-kind-unknown", name))
			continue
		}
		if kind == Classic && strings.TrimSpace(fs.URL) == "" {
			fs.URL = classic.DefaultURL
		}
		src := Source{Name: name, Kind: kind, URL: strings.TrimSpace(fs.URL), Default: fs.Default, State: Active,
			Thumbprint: strings.TrimSpace(fs.Thumbprint), IP: strings.TrimSpace(fs.IP), CAPEM: fs.CAPEM, InsecureTLS: fs.InsecureTLS,
			Share: strings.TrimSpace(fs.Share), SMBNoEncryption: fs.SMBNoEncryption}
		src.Address = NormalizeAddress(src.URL)
		src.AllowRescue = kind == Classic && (fs.AllowRescue == nil || *fs.AllowRescue)
		problems = append(problems, check(src)...)
		set.list = append(set.list, src)
		lg := login{username: getenv(LoginVar(name, UsernamePart)), password: getenv(LoginVar(name, PasswordPart)),
			token: getenv(LoginVar(name, TokenPart))}
		set.logins[name] = lg
		problems = append(problems, checkLogin(src, lg)...)
	}
	return problems, len(f.Sources) > 0
}

func isKind(s string) bool {
	for _, k := range kinds {
		if string(k) == s {
			return true
		}
	}
	return false
}

// checkLogin finds the parts of a file source's login that are not set: a user name and a password for a vCenter, a VBR
// server or a Hyper-V host, a token for an OpenShift cluster, an API key (also read as the token) for a Classic account. Each fault names the variable, never a value.
func checkLogin(src Source, lg login) []error {
	parts := map[string]string{UsernamePart: lg.username, PasswordPart: lg.password}
	order := []string{UsernamePart, PasswordPart}
	if src.Kind == OCPV || src.Kind == Classic {
		parts, order = map[string]string{TokenPart: lg.token}, []string{TokenPart}
	}
	var problems []error
	for _, part := range order {
		if strings.TrimSpace(parts[part]) == "" {
			problems = append(problems, help.Errorf("source-login-missing", src.Name, LoginVar(src.Name, part), src.Kind, src.Name))
		}
	}
	return problems
}

// check finds the faults of one file source.
func check(src Source) []error {
	var problems []error
	required := []string{"url"}
	switch src.Kind {
	case VCenter:
		required = append(required, "thumbprint")
	case HyperV:
		required = append(required, "share")
	}
	values := map[string]string{"url": src.URL, "thumbprint": src.Thumbprint, "share": src.Share}
	for _, r := range required {
		if values[r] == "" {
			problems = append(problems, help.Errorf("source-setting-missing", src.Name, r))
		}
	}
	if i := strings.Index(src.URL, "://"); i >= 0 && !strings.EqualFold(src.URL[:i], "https") {
		problems = append(problems, help.Errorf("source-setting-invalid", src.Name, "url", "it must start with https://"))
	}
	if strings.Contains(src.URL, "@") {
		problems = append(problems, help.Errorf("source-setting-invalid", src.Name, "url",
			"it carries a login; put the login in "+LoginVar(src.Name, UsernamePart)+" and "+LoginVar(src.Name, PasswordPart)+" or "+LoginVar(src.Name, TokenPart)))
	} else if src.URL != "" && src.Address == "" {
		problems = append(problems, help.Errorf("source-setting-invalid", src.Name, "url", "it is not an address"))
	}
	if src.IP != "" && net.ParseIP(src.IP) == nil {
		problems = append(problems, help.Errorf("source-setting-invalid", src.Name, "ip", "it is not an IP address"))
	}
	if src.CAPEM != "" {
		if src.InsecureTLS {
			problems = append(problems, help.Errorf("source-tls-both-settings", src.Name))
		} else if blk, _ := pem.Decode([]byte(src.CAPEM)); blk == nil || blk.Type != "CERTIFICATE" {
			problems = append(problems, help.Errorf("source-setting-invalid", src.Name, "caPem", "it holds no PEM certificate"))
		}
	}
	return problems
}

// settle checks what concerns several sources together: names used twice, defaults, host pins, and shared addresses;
// then it marks the default of each kind.
func (s *Set) settle() []error {
	var problems []error
	count := map[string]int{}
	for _, src := range s.list {
		count[src.Name]++
	}
	reported := map[string]bool{}
	for _, src := range s.list {
		if count[src.Name] > 1 && !reported[src.Name] {
			reported[src.Name] = true
			problems = append(problems, help.Errorf("source-name-duplicate", src.Name))
		}
	}
	for _, k := range kinds {
		var all, marked []int
		for i, src := range s.list {
			if src.Kind != k {
				continue
			}
			all = append(all, i)
			if src.Default || src.Legacy {
				marked = append(marked, i)
			}
		}
		switch {
		case len(marked) > 1:
			var names []string
			for _, i := range marked {
				names = append(names, s.list[i].Name)
			}
			problems = append(problems, help.Errorf("source-default-twice", k, strings.Join(names, ", ")))
		case len(marked) == 1:
			s.list[marked[0]].Default = true
		case len(all) == 1:
			s.list[all[0]].Default = true
		}
	}
	pins := map[string]map[string][]string{} // host name, ip, source names
	for _, src := range s.list {
		if src.IP == "" || src.Address == "" {
			continue
		}
		u, err := url.Parse(src.Address)
		if err != nil {
			continue
		}
		h := u.Hostname()
		if pins[h] == nil {
			pins[h] = map[string][]string{}
		}
		pins[h][src.IP] = append(pins[h][src.IP], src.Name)
	}
	for _, h := range sortedKeys(pins) {
		if len(pins[h]) < 2 {
			continue
		}
		var names []string
		for _, ip := range sortedKeys(pins[h]) {
			names = append(names, pins[h][ip]...)
		}
		problems = append(problems, help.Errorf("source-host-pinned-twice", strings.Join(names, ", ")))
	}
	byAddress := map[string][]string{}
	var order []string
	for _, src := range s.list {
		if src.Address == "" {
			continue
		}
		if byAddress[src.Address] == nil {
			order = append(order, src.Address)
		}
		byAddress[src.Address] = append(byAddress[src.Address], src.Name)
	}
	for _, a := range order {
		if len(byAddress[a]) > 1 {
			s.warnings = append(s.warnings, help.Text("source-address-shared", strings.Join(byAddress[a], ", ")))
		}
	}
	for _, src := range s.list {
		if src.InsecureTLS {
			s.warnings = append(s.warnings, help.Text("source-certificate-not-checked", src.Name))
		}
	}
	for i := range s.list {
		if s.list[i].State == "" {
			s.list[i].State = Active
		}
	}
	return problems
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Holder is the set in force. Each request takes one snapshot with Current and uses it to the end.
type Holder struct{ p atomic.Pointer[Set] }

// NewHolder holds s.
func NewHolder(s *Set) *Holder {
	h := &Holder{}
	h.p.Store(s)
	return h
}

// Current is the set in force; a nil holder holds none.
func (h *Holder) Current() *Set {
	if h == nil {
		return nil
	}
	return h.p.Load()
}

// Swap puts next in force.
func (h *Holder) Swap(next *Set) { h.p.Store(next) }
