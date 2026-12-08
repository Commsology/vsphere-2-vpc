package vbr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// The fake answers a bad login with 401 and echoes the posted form back in the body, as a careless server may.
func TestLoginErrorNeverQuotesPassword(t *testing.T) {
	const pw = "p@ss w0rd&more=1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		raw := r.PostForm.Encode()
		http.Error(w, fmt.Sprintf("bad login; you sent %s and password=%s", raw, r.PostForm.Get("password")), http.StatusUnauthorized)
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL, Username: "svc", Password: pw})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.RestorePoints(context.Background(), RestorePointFilter{})
	if err == nil {
		t.Fatal("want an error")
	}
	for _, leak := range []string{pw, "p%40ss", "p@ss", "w0rd"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error quotes the password (%q): %v", leak, err)
		}
	}
	if help.CodeOf(err) != "vbr-login-failed" || !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("err = %v (code %q)", err, help.CodeOf(err))
	}
}

func TestEveryErrorCarriesACode(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.pem")
	if err := os.WriteFile(empty, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	f := newFakeVBR(t)
	f.routes["GET /api/v1/restorePoints"] = jsonReply(`{not json`)
	f.routes["GET /api/v1/taskSessions"] = func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"boom"}`, 500) }
	f.routes["POST /api/v1/dataIntegration/publish"] = func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"no"}`, 500) }
	f.routes["POST /api/v1/dataIntegration/m1/unpublish"] = func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"no"}`, 500) }
	f.routes["GET /api/v1/dataIntegration"] = jsonReply(`{"data":[],"pagination":{"total":0}}`)
	f.routes["GET /api/v1/sessions/s-failed"] = jsonReply(`{"state":"Stopped","result":{"result":"Failed","message":"Unsupported platform"}}`)
	f.routes["GET /api/v1/sessions/s-wait"] = jsonReply(`{"state":"Working","result":{"result":"None"}}`)

	noID := newFakeVBR(t)
	noID.routes["POST /api/v1/dataIntegration/publish"] = jsonReply(`{}`)

	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	cases := map[string]func() error{
		"no address": func() error { _, err := New(Config{}); return err },
		"missing CA file": func() error {
			_, err := New(Config{BaseURL: "http://x", CAFile: filepath.Join(dir, "none.pem")})
			return err
		},
		"CA without cert": func() error { _, err := New(Config{BaseURL: "http://x", CAFile: empty}); return err },
		"unreachable":     func() error { c, _ := New(Config{BaseURL: dead.URL}); _, err := c.VMs(ctx); return err },
		"bad login": func() error {
			c, _ := New(Config{BaseURL: f.srv.URL, Username: "svc", Password: "wrong"})
			_, err := c.VMs(ctx)
			return err
		},
		"unreadable answer": func() error { _, err := f.client().RestorePoints(ctx, RestorePointFilter{}); return err },
		"server error":      func() error { _, err := f.client().FinishedScans(ctx); return err },
		"no route":          func() error { _, err := f.client().RestorePointDisks(ctx, "x"); return err },
		"publish refused": func() error {
			_, err := f.client().Publish(ctx, "rp", "10.0.0.1", nil, "r")
			return err
		},
		"publish no id": func() error {
			c, _ := New(Config{BaseURL: noID.srv.URL, Username: "svc", Password: "s3cret"})
			_, err := c.Publish(ctx, "rp", "10.0.0.1", nil, "r")
			return err
		},
		"mount failed": func() error { _, err := f.client().WaitMounted(ctx, "s-failed", time.Second); return err },
		"mount timeout": func() error {
			_, err := f.client().WaitMounted(ctx, "s-wait", 5*time.Millisecond)
			return err
		},
		"mount cancelled": func() error { _, err := f.client().WaitMounted(cancelled, "s-wait", time.Second); return err },
		"unpublish":       func() error { return f.client().Unpublish(ctx, "m1") },
	}
	for name, run := range cases {
		err := run()
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		code := help.CodeOf(err)
		if _, ok := help.Lookup(code); code == "" || !ok {
			t.Errorf("%s: error %q has code %q, which is not in the table", name, err, code)
		}
	}
}

func TestChooseRestorePointLatestIDAndTime(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	rps := []RestorePoint{ // newest first
		{ID: "c", Name: "vm1", Type: "Increment", CreationTime: at("2026-11-17T12:00:00Z")},
		{ID: "b", Name: "vm1", Type: "Full", CreationTime: at("2026-11-16T12:00:00Z")},
		{ID: "2026-11-16", Name: "vm1", Type: "Increment", CreationTime: at("2026-11-15T12:00:00Z")},
		{ID: "a", Name: "vm1", Type: "Full", CreationTime: at("2026-11-14T12:00:00Z")},
	}
	for _, c := range []struct {
		spec, want, code string
		note             bool
	}{
		{"", "c", "", false},
		{"latest", "c", "", false},
		{"b", "b", "", false},
		{"2026-11-16", "2026-11-16", "", false}, // an id wins over a date reading
		{"latest-full", "b", "", true},
		{"2026-11-17T00:00:00Z", "b", "", true},
		{"2026-11-14", "a", "", true}, // the whole day counts
		{"2026-11-13", "", "restore-point-none-before", false},
		{"nonsense", "", "restore-point-not-found", false},
	} {
		got, notes, err := ChooseRestorePoint(c.spec, rps)
		if c.code != "" {
			if help.CodeOf(err) != c.code {
				t.Errorf("%q: err = %v, want code %s", c.spec, err, c.code)
			}
			continue
		}
		if err != nil || got.ID != c.want {
			t.Errorf("%q: got %q, %v; want %s", c.spec, got.ID, err, c.want)
		}
		if (len(notes) == 1 && notes[0].Code == "note-restore-point-chosen") != c.note {
			t.Errorf("%q: notes %v, want note=%v", c.spec, notes, c.note)
		}
	}
	if _, _, err := ChooseRestorePoint("latest-full", rps[:1]); help.CodeOf(err) != "restore-point-no-full" {
		t.Errorf("no full: %v", err)
	}
	if _, _, err := ChooseRestorePoint("latest", nil); help.CodeOf(err) != "no-restore-points" {
		t.Errorf("empty: %v", err)
	}
}

func TestConfigFromEnvUnsetPartialAndBothTLS(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	if _, set, err := ConfigFromEnv(env(nil)); set || err != nil {
		t.Fatalf("unset: set=%v err=%v", set, err)
	}

	_, set, err := ConfigFromEnv(env(map[string]string{"VBR_URL": "https://vbr:9419", "VBR_PASSWORD": "hunter2hunter2"}))
	if !set || help.CodeOf(err) != "vbr-settings-incomplete" {
		t.Fatalf("partial: set=%v err=%v", set, err)
	}
	if !strings.Contains(err.Error(), "VBR_USERNAME") || strings.Contains(err.Error(), "VBR_URL") ||
		strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "vbr:9419") {
		t.Fatalf("partial error should name only the missing variable: %v", err)
	}

	_, _, err = ConfigFromEnv(env(map[string]string{"VBR_INSECURE_TLS": "true"}))
	if help.CodeOf(err) != "vbr-settings-incomplete" || !strings.Contains(err.Error(), "VBR_URL, VBR_USERNAME, VBR_PASSWORD") {
		t.Fatalf("only a TLS setting: %v", err)
	}

	full := map[string]string{"VBR_URL": "https://vbr:9419", "VBR_USERNAME": "svc", "VBR_PASSWORD": "pw"}
	cfg, set, err := ConfigFromEnv(env(full))
	if !set || err != nil || cfg.BaseURL != "https://vbr:9419" || cfg.Username != "svc" || cfg.Password != "pw" || cfg.InsecureTLS || cfg.CAFile != "" {
		t.Fatalf("full: %+v set=%v err=%v", cfg, set, err)
	}

	full["VBR_INSECURE_TLS"] = "true"
	if cfg, _, err = ConfigFromEnv(env(full)); err != nil || !cfg.InsecureTLS {
		t.Fatalf("insecure: %+v %v", cfg, err)
	}
	full["VBR_CA_FILE"] = "/etc/vbr.pem"
	if _, _, err = ConfigFromEnv(env(full)); help.CodeOf(err) != "vbr-tls-both-settings" {
		t.Fatalf("both: %v", err)
	}
	full["VBR_INSECURE_TLS"] = "false"
	if cfg, _, err = ConfigFromEnv(env(full)); err != nil || cfg.CAFile != "/etc/vbr.pem" || cfg.InsecureTLS {
		t.Fatalf("ca only: %+v %v", cfg, err)
	}
}

func loginEchoError(t *testing.T, pw string, reply func(r *http.Request) string) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		http.Error(w, reply(r), http.StatusUnauthorized)
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL, Username: "svc", Password: pw})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.VMs(context.Background())
	if err == nil {
		t.Fatal("want an error")
	}
	return err
}

func TestLoginErrorHidesPasswordAcrossTheCutAndInLowercasePercentEncoding(t *testing.T) {
	const pw = "Zq@Xv7!kLm9#Rt4"
	// the password starts a few bytes before the 300-byte cut, so a cut made first would leave a prefix
	for _, pad := range []int{290, 295, 298, 299} {
		err := loginEchoError(t, pw, func(r *http.Request) string { return strings.Repeat("x", pad) + pw + " tail" })
		for _, frag := range []string{"Zq@", "Zq", "Xv7", pw[:4]} {
			if strings.Contains(err.Error(), frag) {
				t.Fatalf("pad %d: fragment %q of the password in %q", pad, frag, err)
			}
		}
	}
	// lowercase percent-encoding of the password, as a server or proxy may echo it
	err := loginEchoError(t, pw, func(r *http.Request) string {
		return "form: password=" + strings.ToLower(url.QueryEscape(pw))
	})
	for _, frag := range []string{"zq%40", "Zq%40", "xv7", "Xv7", "kl"} {
		if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(frag)) {
			t.Fatalf("fragment %q of the encoded password in %q", frag, err)
		}
	}
}

func TestWaitMountedKeepsContextCancelledWhenCancelledDuringListing(t *testing.T) {
	f := newFakeVBR(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.routes["GET /api/v1/dataIntegration"] = func(w http.ResponseWriter, r *http.Request) {
		cancel()
		time.Sleep(50 * time.Millisecond)
		jsonReply(`{"data":[],"pagination":{"total":0}}`)(w, r)
	}
	_, err := f.client().WaitMounted(ctx, "s1", time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want it to wrap context.Canceled", err)
	}
	if help.CodeOf(err) == "" {
		t.Fatalf("err %v has no code", err)
	}
}

func TestInsecureTLSAcceptsTheUsualTrueAndFalseValuesAndRefusesTheRest(t *testing.T) {
	base := map[string]string{"VBR_URL": "https://vbr:9419", "VBR_USERNAME": "svc", "VBR_PASSWORD": "pw"}
	for v, want := range map[string]bool{"true": true, "TRUE": true, "True": true, "1": true, "t": true, "false": false, "0": false, "False": false, " true ": true} {
		env := map[string]string{"VBR_INSECURE_TLS": v}
		for k, x := range base {
			env[k] = x
		}
		cfg, _, err := ConfigFromEnv(func(k string) string { return env[k] })
		if err != nil || cfg.InsecureTLS != want {
			t.Errorf("%q: insecure %v err %v", v, cfg.InsecureTLS, err)
		}
	}
	for _, v := range []string{"yes", "enabled", "ture", "2"} {
		env := map[string]string{"VBR_INSECURE_TLS": v}
		for k, x := range base {
			env[k] = x
		}
		_, set, err := ConfigFromEnv(func(k string) string { return env[k] })
		if !set || help.CodeOf(err) != "v2vd-setting-invalid" || !strings.Contains(err.Error(), "VBR_INSECURE_TLS") {
			t.Errorf("%q: set %v err %v", v, set, err)
		}
	}
}
