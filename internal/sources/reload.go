package sources

import (
	"bufio"
	"bytes"
	"sort"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// EnvFileVar names the variable that holds the path of v2vd's env file, which v2vd reads again at a reload for the
// source variables (spec 3.4a).
const EnvFileVar = "V2V_ENV_FILE"

// IsSourceVar says whether a variable is one a reload takes from the env file: a legacy source variable (GOVC_*, VBR_*,
// HYPERV_*, OCPV_*, CLASSIC_*), a file source's login (V2V_SRC_*) or the path of the sources file. Every other setting needs a
// restart.
func IsSourceVar(name string) bool {
	if name == FileVar || strings.HasPrefix(name, loginPrefix) {
		return true
	}
	for _, k := range kinds {
		if strings.HasPrefix(name, prefixes[k]) {
			return true
		}
	}
	return false
}

// ParseEnvFile reads env file text as systemd reads an EnvironmentFile (systemd.exec(5)): one NAME=value a line; blank
// lines, lines with no "=" and lines starting with # or ; skipped; space around the name and the value dropped. In double
// quotes a backslash keeps a following " \ ` or $ and is itself kept before any other character; in single quotes
// nothing is an escape; outside quotes a backslash keeps the character after it. A line ending in a backslash, which
// systemd joins to the next, is not supported. A fault names its line, never the line's text, which may hold a secret.
func ParseEnvFile(b []byte) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if name == "" || strings.ContainsAny(name, " \t") {
			return nil, help.Errorf("env-file-invalid", n)
		}
		v, ok := unquote(value)
		if !ok {
			return nil, help.Errorf("env-file-invalid", n)
		}
		out[name] = v
	}
	if err := sc.Err(); err != nil {
		return nil, help.Errorf("env-file-invalid", n+1)
	}
	return out, nil
}

// unquote reads one value by the rules of ParseEnvFile. ok is false for a quote that is not closed.
func unquote(v string) (string, bool) {
	var sb strings.Builder
	if v == "" || (v[0] != '"' && v[0] != '\'') {
		for i := 0; i < len(v); i++ {
			if v[i] == '\\' && i+1 < len(v) {
				i++
			}
			sb.WriteByte(v[i])
		}
		return sb.String(), true
	}
	q := v[0]
	if len(v) < 2 || v[len(v)-1] != q {
		return "", false
	}
	body := v[1 : len(v)-1]
	if q == '\'' {
		return body, !strings.ContainsRune(body, '\'')
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '\\' && i+1 < len(body) && strings.IndexByte("\"\\`$", body[i+1]) >= 0:
			i++
			c = body[i]
		case c == '"':
			return "", false
		}
		sb.WriteByte(c)
	}
	return sb.String(), true
}

// ReloadEnv is the environment a reload loads the sources from: each source variable from the env file as it is now
// (empty when the file no longer sets it), and every other name from base, the settings v2vd started with.
func ReloadEnv(file map[string]string, base func(string) string) func(string) string {
	return func(name string) string {
		if IsSourceVar(name) {
			return file[name]
		}
		return base(name)
	}
}

// NeedsRestart is the names, sorted, of the settings other than source variables whose value differs between two
// readings of the env file, including one set in only one of them.
func NeedsRestart(before, now map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range []map[string]string{before, now} {
		for name := range m {
			if seen[name] || IsSourceVar(name) {
				continue
			}
			seen[name] = true
			b, inBefore := before[name]
			a, inNow := now[name]
			if b != a || inBefore != inNow {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Carry is next with each source of old that next lacks and that has a running move (inUse) kept as removing: it serves
// the moves already running on it, with its own settings and login, and takes no new work. It is never the default. A
// source with no running move is not kept. next itself is returned when nothing is kept.
func Carry(old, next *Set, inUse func(name string) bool) *Set {
	if old == nil {
		return next
	}
	var kept []Source
	for _, src := range old.list {
		if _, ok := next.Get(src.Name); ok || !inUse(src.Name) {
			continue
		}
		src.State, src.Default = Removing, false
		kept = append(kept, src)
	}
	if len(kept) == 0 {
		return next
	}
	out := next.clone()
	for _, src := range kept {
		out.list = append(out.list, src)
		out.logins[src.Name] = old.logins[src.Name]
		if e := old.legacyEnv[src.Name]; e != nil {
			out.legacyEnv[src.Name] = e
		}
	}
	return out
}

// Sweep is s without each removing source that no longer has a running move (inUse), and the names it dropped. s itself
// is returned when none is dropped.
func (s *Set) Sweep(inUse func(name string) bool) (*Set, []string) {
	var dropped []string
	for _, src := range s.list {
		if src.State == Removing && !inUse(src.Name) {
			dropped = append(dropped, src.Name)
		}
	}
	if len(dropped) == 0 {
		return s, nil
	}
	out := s.clone()
	out.list = out.list[:0]
	for _, src := range s.list {
		if src.State == Removing && !inUse(src.Name) {
			delete(out.logins, src.Name)
			delete(out.legacyEnv, src.Name)
			continue
		}
		out.list = append(out.list, src)
	}
	return out, dropped
}

// Changes is what a reload from old to next changes, by source name in the order of each set: the sources next adds
// (including one old was removing), the ones whose settings or login differ, and the active sources of old that next
// lacks. A source old was already removing is not removed again.
func Changes(old, next *Set) (added, changed, removed []string) {
	for _, src := range next.list {
		was, ok := old.Get(src.Name)
		switch {
		case !ok || was.State == Removing:
			added = append(added, src.Name)
		case was != src || old.logins[src.Name] != next.logins[src.Name] || !sameLegacyEnv(old, next, src):
			changed = append(changed, src.Name)
		}
	}
	for _, src := range old.list {
		if _, ok := next.Get(src.Name); !ok && src.State != Removing {
			removed = append(removed, src.Name)
		}
	}
	return added, changed, removed
}

// legacyNames are the variables of each kind's legacy source that Changes compares beyond its address, certificate and
// login, which the source and its login already hold.
var legacyNames = map[Kind][]string{
	VCenter: {"GOVC_URL", "GOVC_USERNAME", "GOVC_PASSWORD", "GOVC_THUMBPRINT"},
	VBR:     {"VBR_URL", "VBR_USERNAME", "VBR_PASSWORD", "VBR_CA_FILE", "VBR_INSECURE_TLS"},
	HyperV:  {"HYPERV_URL", "HYPERV_USERNAME", "HYPERV_PASSWORD", "HYPERV_SHARE", "HYPERV_CA_FILE", "HYPERV_CERT_SHA256", "HYPERV_INSECURE_TLS", "HYPERV_SMB_NO_ENCRYPTION", "HYPERV_AUTH", "HYPERV_KRB_REALM", "HYPERV_KRB_KDC", "HYPERV_HOST_ADDR"},
	OCPV:    {"OCPV_API_URL", "OCPV_TOKEN", "OCPV_CA_FILE", "OCPV_INSECURE_TLS"},
	Classic: {"CLASSIC_API_KEY", "CLASSIC_ALLOW_RESCUE", "CLASSIC_COS_INSTANCE", "CLASSIC_COS_API_KEY"},
}

func sameLegacyEnv(old, next *Set, src Source) bool {
	a, b := old.legacyEnv[src.Name], next.legacyEnv[src.Name]
	if a == nil || b == nil {
		return (a == nil) == (b == nil)
	}
	for _, n := range legacyNames[src.Kind] {
		if a(n) != b(n) {
			return false
		}
	}
	return true
}

// KeepSecrets is a copy of s whose Secrets also holds every secret of old that s lacks, for the filters only: a move
// that started before a reload still uses the login it started with, so its logs must still hide it.
func (s *Set) KeepSecrets(old *Set) *Set {
	if old == nil {
		return s
	}
	have := map[string]bool{}
	for _, v := range s.Secrets() {
		have[v] = true
	}
	out := s.clone()
	for _, v := range old.Secrets() {
		if !have[v] {
			have[v] = true
			out.kept = append(out.kept, v)
		}
	}
	return out
}

// clone is a copy of s that can be changed without changing s.
func (s *Set) clone() *Set {
	out := &Set{list: append([]Source(nil), s.list...), logins: map[string]login{}, warnings: append([]string(nil), s.warnings...),
		legacyEnv: map[string]func(string) string{}, kept: append([]string(nil), s.kept...),
		loaded: append([]string(nil), s.loaded...)}
	for k, v := range s.logins {
		out.logins[k] = v
	}
	for k, v := range s.legacyEnv {
		out.legacyEnv[k] = v
	}
	return out
}
