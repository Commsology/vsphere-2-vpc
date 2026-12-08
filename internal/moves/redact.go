package moves

import (
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// redactWriter replaces every secret value in what it writes with ****, so that an error text from vCenter or
// IBM Cloud, or a log line, cannot carry the password or the API key to the terminal.
type redactWriter struct {
	w       io.Writer
	secrets []string
}

func NewRedactWriter(w io.Writer, secrets ...string) io.Writer {
	var s []string
	seen := map[string]bool{}
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			s = append(s, v)
		}
	}
	for _, v := range secrets {
		if v == "" {
			continue
		}
		// A secret can reach the output inside a JSON record or a %q-quoted error, where its quotes and
		// backslashes are escaped; match those forms too.
		add(v)
		if j, err := json.Marshal(v); err == nil {
			add(strings.Trim(string(j), `"`))
		}
		q := strings.Trim(strconv.Quote(v), `"`)
		add(q)
		// an error text made with %q and then stored as JSON holds the quoted form escaped a second time
		if j, err := json.Marshal(q); err == nil {
			add(strings.Trim(string(j), `"`))
		}
	}
	// the longest first, so a form that holds another is replaced whole
	sort.SliceStable(s, func(i, j int) bool { return len(s[i]) > len(s[j]) })
	if len(s) == 0 {
		return w
	}
	return &redactWriter{w: w, secrets: s}
}

func (r *redactWriter) Write(p []byte) (int, error) {
	out := p
	for _, s := range r.secrets {
		out = bytes.ReplaceAll(out, []byte(s), []byte("****"))
	}
	if _, err := r.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// redactString replaces every secret value in s with ****, the same filter the terminal output goes through.
func redactString(s string, secrets ...string) string {
	var b bytes.Buffer
	_, _ = NewRedactWriter(&b, secrets...).Write([]byte(s))
	return b.String()
}

// SecretValues are the values no answer, log or export may show, each as given, URL-query-escaped, URL-path-escaped and
// in the user-info form of a URL: every source secret getenv holds (the legacy passwords and token, the login inside
// GOVC_URL, and each named source's password and token, found through the sources file even when it has a fault) and
// IC_API_KEY. A nil getenv reads the process environment.
func SecretValues(getenv func(string) string) []string {
	if getenv == nil {
		getenv = os.Getenv
	}
	var out []string
	for _, v := range sources.SecretsOf(getenv, os.ReadFile) {
		out = append(out, SecretForms(v)...)
	}
	return append(out, SecretForms(getenv("IC_API_KEY"))...)
}

// SetSecretValues are the secrets of the sources in a set, in the forms SecretValues gives. No set gives none.
func SetSecretValues(set *sources.Set) []string {
	var out []string
	for _, v := range set.Secrets() {
		out = append(out, SecretForms(v)...)
	}
	return out
}

// SecretForms is each value as given, URL-query-escaped, URL-path-escaped and in the user-info form a URL holds between
// "://" and "@". An empty value has none.
func SecretForms(values ...string) []string {
	var out []string
	for _, v := range values {
		if v != "" {
			out = append(out, v, url.QueryEscape(v), url.PathEscape(v), url.User(v).String())
		}
	}
	return out
}

// Redactor returns the filter that replaces every SecretValues value in a text with ****. The API and the command line
// both use it, so their filters cannot differ.
func Redactor(getenv func(string) string) func(string) string {
	return RedactorOf(SecretValues(getenv))
}

// RedactorOf is the filter for these secret values, in every form NewRedactWriter knows, longest first. A caller with
// secrets from more than one source passes them all, so that a value that holds another is hidden whole.
func RedactorOf(secrets []string) func(string) string {
	return func(text string) string { return redactString(text, secrets...) }
}

// SecretFilter is the filter of a move's logs: the SecretValues of getenv, read when it is made, and the secrets of the
// sources h holds, read at each call, so that a login a reload brings in is hidden at once. A nil h holds none.
func SecretFilter(getenv func(string) string, h *sources.Holder) func(string) string {
	base := SecretValues(getenv)
	return func(text string) string {
		return redactString(text, append(base[:len(base):len(base)], SetSecretValues(h.Current())...)...)
	}
}
