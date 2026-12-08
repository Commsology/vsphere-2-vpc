// Package pkgmirror decides which package sources of a guest the worker may contact. A guest's apt sources are the
// guest's own and not trusted: a source can name any address, and the worker sits inside the customer's network and
// reaches IBM Cloud's own service addresses. So only the guest distribution's known mirrors and the mirrors the operator
// lists (V2V_BM_PACKAGE_MIRRORS) are kept, and an address in a range that must never be read from is refused whoever
// lists it. The bare metal driver check and the driver fetch both use this one rule.
package pkgmirror

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Setting is the setting that lists the operator's own mirrors, comma separated host names.
const Setting = "V2V_BM_PACKAGE_MIRRORS"

// KeysDir is where the worker places the guest's keyrings for a probe; a Signed-By path is moved here.
const KeysDir = "/run/v2v-bm-apt/keys"

// distroHosts are the mirrors of each distribution. A name that starts with *. matches any subdomain, not the domain.
// IBM Cloud's own mirror names are not here: they resolve into IBM's service range (161.26.0.0/16), which is refused
// below, and an operator cannot list a name that resolves there.
var distroHosts = map[string][]string{
	"ubuntu": {"archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com", "*.archive.ubuntu.com"},
	"debian": {"deb.debian.org", "security.debian.org"},
}

// DistroHosts is the mirrors known for a guest system.
func DistroHosts(system string) []string { return append([]string(nil), distroHosts[system]...) }

var blockedRanges = mustCIDRs("169.254.0.0/16", "fe80::/10", "127.0.0.0/8", "::1/128", "0.0.0.0/8", "::/128", "161.26.0.0/16", "166.8.0.0/14")

func mustCIDRs(c ...string) []*net.IPNet {
	var n []*net.IPNet
	for _, s := range c {
		_, p, err := net.ParseCIDR(s)
		if err != nil {
			panic(err)
		}
		n = append(n, p)
	}
	return n
}

// BlockedIP says whether the worker must never read from ip: link-local, loopback, unspecified, and IBM Cloud's
// metadata and service ranges.
func BlockedIP(ip net.IP) bool {
	for _, n := range blockedRanges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

var hostRE = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// ParseOperatorHosts reads the setting: host names, comma separated, in lower case, each a name or *.name. Anything with a
// scheme, a path, a port, a login or a space is an error.
func ParseOperatorHosts(csv string) ([]string, error) {
	var out []string
	for _, h := range strings.Split(csv, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if !hostRE.MatchString(h) {
			return nil, fmt.Errorf("%q is not a host name", h)
		}
		out = append(out, h)
	}
	return dedupe(out), nil
}

// OperatorHosts is the valid host names of the setting; an invalid one is left out.
func OperatorHosts(csv string) []string {
	var out []string
	for _, h := range strings.Split(csv, ",") {
		if v, err := ParseOperatorHosts(h); err == nil {
			out = append(out, v...)
		}
	}
	return dedupe(out)
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

var safeSourceName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// SafeSourceName says whether the name of a file in sources.list.d is plain: letters, digits, dot, underscore and
// hyphen only. A guest controls these names, so one with a space, a glob character or a slash is never used.
func SafeSourceName(name string) bool { return safeSourceName.MatchString(name) }

// Resolver looks up the addresses of a host name.
type Resolver func(host string) ([]net.IP, error)

// Result is the filtered files and what was dropped.
type Result struct {
	// Files holds the source files that were given, with every source or option that is refused taken out. Only
	// sources.list and sources.list.d files under etc/apt are returned.
	Files map[string][]byte
	// Kept is how many sources remain.
	Kept int
	// Dropped is the host (or URI scheme, for a source with no host) of each dropped source, sorted, with no login.
	Dropped []string
}

type filterer struct {
	files   map[string][]byte
	allow   []string
	resolve Resolver
	kept    int
	dropped map[string]bool
}

// Filter keeps the sources of files whose host is a mirror of system or one of operator, that resolve to no refused
// address, and whose scheme is http or https. It removes trusted, allow-insecure and similar options, and keeps
// Signed-By only for a path in /usr/share/keyrings or /etc/apt/keyrings, moved to KeysDir.
func Filter(system string, operator []string, files map[string][]byte, resolve Resolver) Result {
	f := &filterer{files: files, allow: append(DistroHosts(system), operator...), resolve: resolve, dropped: map[string]bool{}}
	res := Result{Files: map[string][]byte{}}
	for name, data := range files {
		if strings.HasPrefix(name, "etc/apt/sources.list.d/") && !SafeSourceName(strings.TrimPrefix(name, "etc/apt/sources.list.d/")) {
			continue
		}
		switch {
		case name == "etc/apt/sources.list" || (strings.HasPrefix(name, "etc/apt/sources.list.d/") && strings.HasSuffix(name, ".list")):
			res.Files[name] = []byte(f.list(string(data)))
		case strings.HasPrefix(name, "etc/apt/sources.list.d/") && strings.HasSuffix(name, ".sources"):
			res.Files[name] = []byte(f.deb822(string(data)))
		}
	}
	res.Kept = f.kept
	for h := range f.dropped {
		res.Dropped = append(res.Dropped, h)
	}
	sort.Strings(res.Dropped)
	return res
}

func (f *filterer) hostAllowed(h string) bool {
	h = strings.ToLower(h)
	listed := false
	for _, a := range f.allow {
		if a == h || (strings.HasPrefix(a, "*.") && strings.HasSuffix(h, a[1:]) && len(h) > len(a)-1) {
			listed = true
		}
	}
	if ip := net.ParseIP(h); ip != nil {
		return listed && !BlockedIP(ip)
	}
	if !listed {
		return false
	}
	ips, err := f.resolve(h)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if BlockedIP(ip) {
			return false
		}
	}
	return true
}

// mirrorFileScheme is how a Debian cloud image names its sources: a file that holds the real mirror addresses.
const mirrorFileScheme = "mirror+file:"

// mirrorList returns the addresses listed in the file a mirror+file source names, read from the guest's own files. Only
// a file under /etc/apt is read. A line is an address, optionally followed by options; a line that is itself a
// mirror source is not followed. ok is false when the file is not usable.
func (f *filterer) mirrorList(raw string) ([]string, bool) {
	// A file URI has three slashes (mirror+file:///etc/apt/...); the one-slash path form is also read.
	p := strings.TrimPrefix(strings.TrimPrefix(raw, mirrorFileScheme), "//")
	if !strings.HasPrefix(p, "/etc/apt/") || strings.Contains(p, "..") || strings.Contains(p, "//") {
		return nil, false
	}
	data, found := f.files[strings.TrimPrefix(p, "/")]
	if !found {
		return nil, false
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if fs := strings.Fields(line); len(fs) > 0 && !strings.HasPrefix(fs[0], "#") {
			out = append(out, fs[0])
		}
	}
	return out, len(out) > 0
}

// uris returns the addresses a source stands for, each with no login and allowed. A mirror+file source stands for the
// addresses in its file. A refused one is counted in dropped.
func (f *filterer) uris(raw string) []string {
	if !strings.HasPrefix(raw, mirrorFileScheme) {
		if u, ok := f.uri(raw); ok {
			return []string{u}
		}
		return nil
	}
	listed, ok := f.mirrorList(raw)
	if !ok {
		f.dropped[mirrorFileScheme] = true
		return nil
	}
	var out []string
	for _, l := range listed {
		if u, ok := f.uri(l); ok {
			out = append(out, u)
		}
	}
	return out
}

// uri returns the address with no login, and whether it may be used. A refused one is counted in dropped by host.
func (f *filterer) uri(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		name := "unparseable"
		if err == nil && u.Scheme != "" {
			name = u.Scheme + ":"
		}
		if err == nil && u.Hostname() != "" {
			name = u.Hostname()
		}
		f.dropped[name] = true
		return "", false
	}
	if !f.hostAllowed(u.Hostname()) {
		f.dropped[strings.ToLower(u.Hostname())] = true
		return "", false
	}
	u.User = nil
	return u.String(), true
}

var insecureOptions = map[string]bool{"trusted": true, "allow-insecure": true, "allow-weak": true, "allow-downgrade-to-insecure": true}

// keyPath moves a keyring path into KeysDir, or says it is not one of the guest's keyring folders.
func keyPath(p string) (string, bool) {
	for _, d := range []string{"/usr/share/keyrings/", "/etc/apt/keyrings/"} {
		if rest, ok := strings.CutPrefix(p, d); ok {
			if rest == "" || strings.ContainsAny(rest, "/ \t") || strings.Contains(rest, "..") {
				return "", false
			}
			return KeysDir + "/" + rest, true
		}
	}
	return "", false
}

func signedBy(v string) (string, bool) {
	var out []string
	for _, p := range strings.Split(v, ",") {
		k, ok := keyPath(strings.TrimSpace(p))
		if !ok {
			return "", false
		}
		out = append(out, k)
	}
	return strings.Join(out, ","), len(out) > 0
}

var listRE = regexp.MustCompile(`^(deb|deb-src)\s+(?:\[([^\]]*)\]\s+)?(\S+)\s*(.*)$`)

func (f *filterer) list(text string) string {
	var out strings.Builder
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		m := listRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		uris := f.uris(m[3])
		if len(uris) == 0 {
			continue
		}
		var opts []string
		for _, o := range strings.Fields(m[2]) {
			k, v, _ := strings.Cut(o, "=")
			switch {
			case insecureOptions[strings.ToLower(k)]:
			case strings.ToLower(k) == "signed-by":
				if kp, ok := signedBy(v); ok {
					opts = append(opts, "signed-by="+kp)
				}
			default:
				opts = append(opts, o)
			}
		}
		for _, uri := range uris {
			out.WriteString(m[1] + " ")
			if len(opts) > 0 {
				out.WriteString("[" + strings.Join(opts, " ") + "] ")
			}
			out.WriteString(uri + " " + m[4] + "\n")
			f.kept++
		}
	}
	return out.String()
}

func (f *filterer) deb822(text string) string {
	var out []string
	for _, stanza := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		var lines []string
		hasURI := false
		fields := strings.Split(stanza, "\n")
		for i := 0; i < len(fields); i++ {
			l := fields[i]
			if strings.TrimSpace(l) == "" || strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
			key, val, ok := strings.Cut(l, ":")
			if !ok || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") {
				continue
			}
			var cont []string
			for i+1 < len(fields) && (strings.HasPrefix(fields[i+1], " ") || strings.HasPrefix(fields[i+1], "\t")) {
				cont = append(cont, fields[i+1])
				i++
			}
			val = strings.TrimSpace(val)
			switch strings.ToLower(key) {
			case "trusted", "allow-insecure", "allow-weak", "allow-downgrade-to-insecure":
			case "signed-by":
				if len(cont) == 0 {
					if kp, ok := signedBy(val); ok {
						lines = append(lines, key+": "+kp)
					}
				}
			case "uris":
				var good []string
				for _, u := range strings.Fields(val) {
					good = append(good, f.uris(u)...)
				}
				if len(good) > 0 {
					hasURI = true
					f.kept += len(good)
					lines = append(lines, key+": "+strings.Join(good, " "))
				}
			default:
				lines = append(lines, key+": "+val)
				for _, c := range cont {
					lines = append(lines, c)
				}
			}
		}
		if hasURI {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n\n") + "\n"
}
