package api

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// guideRow is a call row of a table in the API reference page: its first cell is the method and path in code quotes.
var guideRow = regexp.MustCompile("^\\| `([A-Z]+ /[^`]*)` \\| ([^|]*)\\|")

// The API reference page lists every route of the route table, and no other, and marks the open ones "No login".
func TestAPIReferencePageListsEveryRoute(t *testing.T) {
	page, err := os.ReadFile("../../docs/guide/api-reference.md")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{} // call -> marked No login
	for _, line := range strings.Split(string(page), "\n") {
		if m := guideRow.FindStringSubmatch(line); m != nil {
			listed[m[1]] = strings.HasPrefix(m[2], "No login.")
		}
	}
	served := map[string]bool{}
	for _, rt := range (&Server{}).routes() {
		call := rt.method + " " + rt.path
		served[call] = true
		open, ok := listed[call]
		if !ok {
			t.Errorf("served but not in docs/guide/api-reference.md: %s", call)
		} else if open != rt.public {
			t.Errorf("%s: the page says No login=%v, the route is public=%v", call, open, rt.public)
		}
	}
	var extra []string
	for call := range listed {
		if !served[call] {
			extra = append(extra, call)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		t.Errorf("in docs/guide/api-reference.md but not served: %v", extra)
	}
}
