package vpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
)

func TestTagAttachesUserTagsByCRN(t *testing.T) {
	var got map[string]any
	var path, query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"resource_id":"crn:a","is_error":false}]}`))
	}))
	defer srv.Close()
	c, err := newSDKClientAt(srv.URL, "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	c.tagURL = srv.URL
	if err := c.Tag(context.Background(), []string{"crn:a", "crn:b"}, []string{"project:x", "lab"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, "/v3/tags/attach") {
		t.Fatalf("path %q", path)
	}
	if !strings.Contains(query, "tag_type=user") {
		t.Errorf("query %q is not for user tags", query)
	}
	b, _ := json.Marshal(got)
	for _, want := range []string{`"crn:a"`, `"crn:b"`, `"project:x"`, `"lab"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("request %s lacks %s", b, want)
		}
	}
}

func TestTagReportsAResourceTheIndexRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"resource_id":"crn:a","is_error":true}]}`))
	}))
	defer srv.Close()
	c, _ := newSDKClientAt(srv.URL, "eu-de", &core.NoAuthAuthenticator{})
	c.tagURL = srv.URL
	err := c.Tag(context.Background(), []string{"crn:a"}, []string{"lab"})
	if err == nil || !strings.Contains(err.Error(), "crn:a") {
		t.Fatalf("err = %v", err)
	}
}
