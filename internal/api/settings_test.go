package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSettingsAreShownAsGiven(t *testing.T) {
	e := newEnv(t, 0)
	e.deps.Settings = Settings{DefaultRegion: "eu-de", DefaultWorkerProfile: "bx2-4x16", DefaultWorkerBootGB: 50, MaxMoves: 10, MaxVeeamMoves: 2,
		AccessGroup: "AccessGroupId-1", VCenter: "vc.example", VBR: "vbr.example:9419", HyperV: "hv.example:5986", OCPV: "api.sno.example:6443", Classic: "api.softlayer.com", PrivateEndpoints: true, DefaultTags: []string{"project:vsphere-2-vpc"}, Version: "1.2.3"}
	e.h = New(e.deps)
	rec := get(e.h, "/settings")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"defaultRegion": "eu-de", "defaultWorkerProfile": "bx2-4x16", "defaultWorkerBootGB": 50.0, "maxMoves": 10.0, "maxVeeamMoves": 2.0,
		"accessGroup": "AccessGroupId-1", "vcenter": "vc.example", "vbr": "vbr.example:9419", "hyperv": "hv.example:5986", "ocpv": "api.sno.example:6443", "classic": "api.softlayer.com", "privateEndpoints": true, "version": "1.2.3"}
	if tags, _ := got["defaultTags"].([]any); len(tags) != 1 || tags[0] != "project:vsphere-2-vpc" {
		t.Errorf("defaultTags = %v", got["defaultTags"])
	}
	delete(got, "defaultTags")
	if len(got) != len(want) {
		t.Fatalf("fields %v, want exactly %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

// Whatever the environment holds, no secret reaches the answer: not through a field, and not through a value the
// settings quote.
func TestSettingsCarryNoSecret(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"GOVC_PASSWORD", "VBR_PASSWORD", "IC_API_KEY"} {
		env[name] = "secret-of-" + name
	}
	e := newEnv(t, 0)
	e.deps.Moves.Getenv = func(k string) string { return env[k] }
	// even a settings value that carries a secret is hidden, because every answer passes the secret filter
	e.deps.Settings = Settings{VCenter: "vc.example", VBR: "vbr.example", AccessGroup: "g-" + env["IC_API_KEY"]}
	e.h = New(e.deps)
	rec := get(e.h, "/settings")
	for name, v := range env {
		if strings.Contains(rec.Body.String(), v) {
			t.Errorf("%s is in the answer: %s", name, rec.Body)
		}
	}
	if !strings.Contains(rec.Body.String(), "****") {
		t.Errorf("the filter did not run: %s", rec.Body)
	}
}
