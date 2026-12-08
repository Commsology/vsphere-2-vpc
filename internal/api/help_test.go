package api

import (
	"net/http"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

type helpRow struct {
	Code     string `json:"code"`
	Kind     string `json:"kind"`
	Template string `json:"template"`
	Link     string `json:"link"`
}

func TestHelpListsEveryTableEntry(t *testing.T) {
	e := newEnv(t, 0)
	rows := decode[[]helpRow](t, get(e.h, "/help"))
	entries := help.Entries()
	if len(rows) != len(entries) {
		t.Fatalf("%d rows, the table has %d", len(rows), len(entries))
	}
	for i, en := range entries {
		want := helpRow{Code: en.Code, Kind: string(en.Kind), Template: en.Template, Link: help.Link(en.Code)}
		if rows[i] != want {
			t.Fatalf("row %d: %+v, want %+v", i, rows[i], want)
		}
	}
	one := decode[helpRow](t, get(e.h, "/help/plan-no-zone"))
	if one.Code != "plan-no-zone" || one.Kind != string(help.Refusal) || one.Link != help.Link("plan-no-zone") {
		t.Fatalf("%+v", one)
	}
	rec := get(e.h, "/help/no-such-code")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
	wantErrorCode(t, decodeError(t, rec), "help-code-unknown")
}
