package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
)

func TestTicketHandlerRefusesShortToken(t *testing.T) {
	for _, tok := range []string{"", "short"} {
		src := nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) { return nfc.Ticket{}, nil })
		h := TicketHandler(src, tok)
		req := httptest.NewRequest(http.MethodGet, "/ticket", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q: got %d, want 401", tok, rec.Code)
		}
	}
}

func TestStartInPlaceRefusesUnsafeNames(t *testing.T) {
	s := &Session{R: &fakeRunner{reply: func(string) (string, error) { return "started", nil }}}
	cases := []struct {
		domain string
		devs   []string
	}{
		{"v2v; rm -rf /", []string{"vdb"}},
		{"v2v-ok", []string{"vdb$(id)"}},
		{"v2v-ok", []string{"../vdb"}},
		{"", []string{"vdb"}},
	}
	for _, c := range cases {
		if err := s.StartInPlace(context.Background(), c.domain, c.devs, false, ""); err == nil {
			t.Errorf("domain %q devs %q: want an error", c.domain, c.devs)
		}
	}
}
