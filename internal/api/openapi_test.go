// Copied from veeam-vpc-restore@14e0e58 internal/api/openapi_test.go; changed: the route test is named for what it checks; the cookie is v2v_session.

package api

import (
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type openAPIDoc struct {
	OpenAPI string `yaml:"openapi"`
	Servers []struct {
		URL string `yaml:"url"`
	} `yaml:"servers"`
	Paths map[string]map[string]struct {
		Summary    string                 `yaml:"summary"`
		Security   *[]map[string][]string `yaml:"security"`
		Parameters []map[string]any       `yaml:"parameters"`
		Responses  map[string]any         `yaml:"responses"`
	} `yaml:"paths"`
	Components struct {
		Schemas         map[string]any `yaml:"schemas"`
		SecuritySchemes map[string]any `yaml:"securitySchemes"`
	} `yaml:"components"`
}

func loadDoc(t *testing.T) openAPIDoc {
	t.Helper()
	var d openAPIDoc
	if err := yaml.Unmarshal(OpenAPI, &d); err != nil {
		t.Fatalf("openapi.yaml does not parse: %v", err)
	}
	return d
}

func TestOpenAPIIs31WithTheRightServer(t *testing.T) {
	d := loadDoc(t)
	if !strings.HasPrefix(d.OpenAPI, "3.1") {
		t.Fatalf("openapi %q", d.OpenAPI)
	}
	if len(d.Servers) != 1 || d.Servers[0].URL != Prefix {
		t.Fatalf("servers %+v", d.Servers)
	}
}

func TestOpenAPIListsEveryRoute(t *testing.T) {
	d := loadDoc(t)
	described := map[string]bool{}
	for path, ops := range d.Paths {
		for method := range ops {
			described[strings.ToUpper(method)+" "+path] = true
		}
	}
	served := map[string]bool{}
	for _, rt := range (&Server{}).routes() {
		served[rt.method+" "+rt.path] = true
	}
	var missing, extra []string
	for k := range served {
		if !described[k] {
			missing = append(missing, k)
		}
	}
	for k := range described {
		if !served[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("served but not in openapi.yaml: %v", missing)
	}
	if len(extra) > 0 {
		t.Errorf("in openapi.yaml but not served: %v", extra)
	}
}

func TestOpenAPIOperationsHaveResponsesAndLoginMatchesRoutes(t *testing.T) {
	d := loadDoc(t)
	if len(d.Components.SecuritySchemes) == 0 {
		t.Fatal("no security scheme declared")
	}
	for _, rt := range (&Server{}).routes() {
		op, ok := d.Paths[rt.path][strings.ToLower(rt.method)]
		if !ok {
			continue // reported by the coverage test
		}
		if op.Summary == "" || len(op.Responses) == 0 {
			t.Errorf("%s %s lacks a summary or responses", rt.method, rt.path)
		}
		open := op.Security != nil && len(*op.Security) == 0
		if open != rt.public {
			t.Errorf("%s %s: login in the description (open=%v) disagrees with the route (public=%v)", rt.method, rt.path, open, rt.public)
		}
	}
}

func TestOpenAPIIsServed(t *testing.T) {
	rec := get(newEnv(t, 0).h, "/openapi.yaml")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/yaml") {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec.Body.String() != string(OpenAPI) {
		t.Fatal("the served description differs from the embedded one")
	}
}

func TestOpenAPIDescribesTheHelpFieldsAndTheViews(t *testing.T) {
	schemas := loadDoc(t).Components.Schemas
	props := func(name string) map[string]any {
		s, ok := schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("no schema %s", name)
		}
		p, _ := s["properties"].(map[string]any)
		return p
	}
	for schema, fields := range map[string][]string{
		"Error":        {"error", "next", "code", "help", "refusals"},
		"Message":      {"code", "message", "help"},
		"SavedPlan":    {"id", "created", "createdBy", "plan", "warnings"},
		"StartRequest": {"mode", "plan", "planId"},
		"MoveView":     {"record", "runHere", "attention", "predicted", "measured", "bareMetalBill"},
		"HelpEntry":    {"code", "kind", "template", "link"},
	} {
		for _, f := range fields {
			if _, ok := props(schema)[f]; !ok {
				t.Errorf("schema %s has no field %s", schema, f)
			}
		}
	}
}

func TestOpenAPIDescribesTheBareMetalBill(t *testing.T) {
	schemas := loadDoc(t).Components.Schemas
	bill, ok := schemas["BareMetalBill"].(map[string]any)
	if !ok {
		t.Fatal("no schema BareMetalBill")
	}
	props, _ := bill["properties"].(map[string]any)
	for _, f := range []string{"serverHours", "estimatedUsd", "hourlyUsd", "hourlyKnown"} {
		if _, ok := props[f]; !ok {
			t.Errorf("schema BareMetalBill has no field %s", f)
		}
	}
}

func TestOpenAPIDescribesBrowserSignInAndTheCSRFHeader(t *testing.T) {
	d := loadDoc(t)
	cookie, ok := d.Components.SecuritySchemes["session"].(map[string]any)
	if !ok || cookie["type"] != "apiKey" || cookie["in"] != "cookie" || cookie["name"] != SessionCookie {
		t.Fatalf("the session cookie scheme is missing or wrong: %v", d.Components.SecuritySchemes["session"])
	}
	for _, rt := range (&Server{}).routes() {
		if rt.public || safeMethod(rt.method) {
			continue
		}
		op := d.Paths[rt.path][strings.ToLower(rt.method)]
		found := false
		for _, p := range op.Parameters {
			if p["$ref"] == "#/components/parameters/CSRFToken" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s %s changes something with a session cookie, so its description must list the X-CSRF-Token header", rt.method, rt.path)
		}
	}
	if !strings.Contains(string(OpenAPI), "X-CSRF-Token") || !strings.Contains(string(OpenAPI), "8 hours") {
		t.Error("the description does not explain the CSRF header and the 8-hour session")
	}
}

// Every call that reads a source, and the move list, takes ?source=<name>; the plan, the request and the answers name
// the source; a move record keeps it.
func TestOpenAPIDescribesTheSourceOfEachCall(t *testing.T) {
	d := loadDoc(t)
	for _, path := range []string{"/vsphere/vms", "/vbr/vms", "/vbr/vms/{name}/restore-points", "/hyperv/vms", "/ocpv/vms", "/moves"} {
		found := false
		for _, p := range d.Paths[path]["get"].Parameters {
			if p["name"] == "source" && p["in"] == "query" {
				found = true
			}
		}
		if !found {
			t.Errorf("GET %s does not describe ?source=", path)
		}
	}
	for schema, field := range map[string]string{"ProposeRequest": "sourceName", "Plan": "sourceName", "SavedPlan": "sourceName", "Record": "source", "MoveView": "sourceName"} {
		s, _ := d.Components.Schemas[schema].(map[string]any)
		props, _ := s["properties"].(map[string]any)
		if _, ok := props[field]; !ok {
			t.Errorf("schema %s has no %s", schema, field)
		}
	}
}

func TestOpenAPIDescribesReusingABareMetalServer(t *testing.T) {
	schemas := loadDoc(t).Components.Schemas
	props := func(s map[string]any) map[string]any {
		p, _ := s["properties"].(map[string]any)
		return p
	}
	req, _ := schemas["ProposeRequest"].(map[string]any)
	for _, f := range []string{"reuseServer", "confirmWipe"} {
		if _, ok := props(req)[f]; !ok {
			t.Errorf("schema ProposeRequest has no field %s", f)
		}
	}
	rec, _ := schemas["Record"].(map[string]any)
	bm, _ := props(rec)["bareMetal"].(map[string]any)
	if _, ok := props(bm)["reused"]; !ok {
		t.Error("the record's bareMetal has no field reused")
	}
}
