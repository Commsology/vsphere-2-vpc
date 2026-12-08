package ova

import (
	"bytes"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// minValueLen is the shortest query value that is hidden on its own. A shorter value, such as v=1, would blank out
// unrelated text; the whole query string is always hidden, which covers it.
const minValueLen = 6

// Secrets are the parts of an OVA's address that no log, record or message may show: its whole query string, each
// value in the query, and the password of a login in the address. The address without its query (SafeURL) is not one.
func Secrets(rawURL string) []string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil
	}
	var out []string
	add := func(v string) {
		if v == "" {
			return
		}
		out = append(out, v, url.QueryEscape(v), url.PathEscape(v))
		for _, escape := range []bool{true, false} {
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(escape)
			if enc.Encode(v) == nil {
				out = append(out, strings.Trim(strings.TrimSpace(b.String()), `"`))
			}
		}
	}
	add(u.RawQuery)
	add(u.Fragment)
	for _, vals := range u.Query() {
		for _, v := range vals {
			if len(v) >= minValueLen {
				add(v)
			}
		}
	}
	for _, v := range rawValues(u.RawQuery) {
		if len(v) >= minValueLen {
			add(v)
		}
	}
	if u.User != nil {
		if pw, ok := u.User.Password(); ok && len(pw) >= minValueLen {
			add(pw)
		}
	}
	return out
}

// rawValues are the values of a query string as they are written, still percent-encoded.
func rawValues(rawQuery string) []string {
	var out []string
	for _, pair := range strings.Split(rawQuery, "&") {
		if _, v, ok := strings.Cut(pair, "="); ok {
			out = append(out, v)
		}
	}
	return out
}

// Redact replaces every secret in text with ****, the longest first so that one that holds another is hidden whole.
func Redact(text string, secrets []string) string {
	if len(secrets) == 0 {
		return text
	}
	sorted := append([]string(nil), secrets...)
	sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	for _, s := range sorted {
		if s != "" {
			text = strings.ReplaceAll(text, s, "****")
		}
	}
	return text
}
