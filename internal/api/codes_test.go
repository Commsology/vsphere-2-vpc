// Copied from veeam-vpc-restore@14e0e58 internal/api/codes_test.go; changed: one case per code of the move and plan calls, in place of the restore, VBR and VPC cases.

package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

func wantErrorCode(t *testing.T, e errorBody, code string) {
	t.Helper()
	if e.Code != code || e.Help != help.Link(code) {
		t.Fatalf("code %q help %q, want %s (%s)", e.Code, e.Help, code, e.Error)
	}
}

// noFlush is a response writer that cannot stream.
type noFlush struct{ http.ResponseWriter }

func TestEveryErrorOfTheAPICarriesACodeAndAHelpLink(t *testing.T) {
	e := newEnv(t, 0)
	saved := e.proposed(t, proposeBody)
	done := e.runningRecord(t, "d1", false)
	done.Outcome.Status = store.StatusSucceeded
	_ = e.st.SaveRecord(done)
	e.runningRecord(t, "c1", false)
	failing := e.deps
	failing.Runner = failingRunner{e.run}
	noLogin := e.deps
	noLogin.Auth = nil
	brokenLogin := e.deps
	brokenLogin.Auth = &fakeAuth{err: errors.New("iam unreachable")}
	inline := func(mode string) string {
		p := saved.Plan
		return mustJSON(t, map[string]any{"mode": mode, "plan": p})
	}
	cases := []struct {
		name   string
		call   func() *httptest.ResponseRecorder
		status int
		code   string
	}{
		{"unknown path", func() *httptest.ResponseRecorder { return call(e.h, "GET", "/nope", "", "") }, 404, "no-such-call"},
		{"wrong method", func() *httptest.ResponseRecorder { return call(e.h, "POST", "/healthz", "", "") }, 405, "method-not-allowed"},
		{"login check missing", func() *httptest.ResponseRecorder { return get(New(noLogin), "/plans") }, 503, "login-check-missing"},
		{"login check failed", func() *httptest.ResponseRecorder { return get(New(brokenLogin), "/plans") }, 500, "login-check-failed"},
		{"bad JSON", func() *httptest.ResponseRecorder { return post(e.h, "/plans", "{") }, 400, "request-body-invalid"},
		{"streaming unsupported", func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", Prefix+"/moves/c1/events", nil)
			req.Header.Set("Authorization", "Bearer tok")
			e.h.ServeHTTP(noFlush{rec}, req)
			return rec
		}, 500, "streaming-unsupported"},
		{"move not found", func() *httptest.ResponseRecorder { return get(e.h, "/moves/nope") }, 404, "move-not-found"},
		{"plan not found", func() *httptest.ResponseRecorder { return get(e.h, "/plans/nope") }, 404, "plan-not-found"},
		{"plan id not found on start", func() *httptest.ResponseRecorder { return post(e.h, "/moves", `{"mode":"cold","planId":"nope"}`) }, 404, "plan-not-found"},
		{"help code unknown", func() *httptest.ResponseRecorder { return get(e.h, "/help/nope") }, 404, "help-code-unknown"},
		{"start needs one plan", func() *httptest.ResponseRecorder { return post(e.h, "/moves", `{"mode":"cold"}`) }, 422, "move-start-needs-one-plan"},
		{"start needs a mode", func() *httptest.ResponseRecorder { return post(e.h, "/moves", `{"planId":"`+saved.ID+`"}`) }, 422, "move-needs-cold-or-warm"},
		{"start mode mismatch", func() *httptest.ResponseRecorder { return post(e.h, "/moves", inline(plan.ModeWarm)) }, 422, "move-mode-mismatch"},
		{"start failed", func() *httptest.ResponseRecorder { return post(New(failing), "/moves", inline(plan.ModeCold)) }, 500, "move-start-failed"},
		{"cancel failed", func() *httptest.ResponseRecorder { return post(New(failing), "/moves/c1/cancel", "") }, 500, "move-cancel-failed"},
		{"cancel of a missing move", func() *httptest.ResponseRecorder { return post(e.h, "/moves/nope/cancel", "") }, 404, "move-not-found"},
		{"cancel of a finished move", func() *httptest.ResponseRecorder { return post(e.h, "/moves/d1/cancel", "") }, 409, "move-not-running"},
		{"switchover of a cold move", func() *httptest.ResponseRecorder { return post(e.h, "/moves/c1/switchover", "") }, 409, "switchover-not-warm"},
		{"resume of a finished move", func() *httptest.ResponseRecorder { return post(e.h, "/moves/d1/resume", "") }, 409, "resume-move-finished"},
		{"publish withdrawn on a move with no lost publish", func() *httptest.ResponseRecorder { return post(e.h, "/moves/c1/publish-withdrawn", "") }, 409, "release-move-no-publish"},
		{"release of a move that succeeded", func() *httptest.ResponseRecorder { return post(e.h, "/moves/c1/release", "") }, 409, "release-move-succeeded"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := c.call()
			if rec.Code != c.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, c.status, rec.Body)
			}
			wantErrorCode(t, decodeError(t, rec), c.code)
		})
	}
}
