package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
)

const clTestKey = "classic-key-do-not-print-5521"

type fakeClassicAccount struct {
	server classic.Server
	err    error
	asked  []string
}

func (f *fakeClassicAccount) ResolveID(_ context.Context, k classic.Kind, ref string) (int, error) {
	f.asked = append(f.asked, string(k)+" "+ref)
	if f.err != nil {
		return 0, f.err
	}
	return f.server.ID, nil
}
func (f *fakeClassicAccount) Describe(context.Context, classic.Kind, int) (classic.Server, error) {
	return f.server, nil
}

func classicEnv(t *testing.T) (*env, *fakeClassicAccount) {
	t.Helper()
	e := newEnv(t, 0)
	f := &fakeClassicAccount{server: classic.Server{ID: 1001, Hostname: "web01", Domain: "example.test", Datacenter: "fra02", Cores: 4, MemoryMB: 8192,
		OS: "Ubuntu 22.04-64 Minimal for VSI", OSCode: "UBUNTU_22_64", PowerState: classic.PowerOn, RootPasswordRecorded: true,
		Disks: []classic.Disk{{Device: "0", Name: "boot", SizeBytes: 25 * gib}, {Device: "1", Name: "data", SizeBytes: 100 * gib}}}}
	e.deps.Moves.NewClassic = func(classic.Config) (moves.Classic, error) { return f, nil }
	e.deps.Moves.Getenv = func(k string) string {
		if k == "CLASSIC_API_KEY" {
			return clTestKey
		}
		return testEnv[k]
	}
	e.h = New(e.deps)
	return e, f
}

func TestClassicVirtualServerLookupAnswersTheDescribeCall(t *testing.T) {
	e, f := classicEnv(t)
	rec := get(e.h, "/classic/virtual-servers?ref=web01")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := decode[map[string]any](t, rec)
	if got["id"] != float64(1001) || got["hostname"] != "web01.example.test" || got["readWay"] != "rescue" || got["disks"] != float64(2) || got["rescueAllowed"] != true {
		t.Fatalf("answer %v", got)
	}
	if strings.Join(f.asked, "|") != "vsi web01" || strings.Contains(rec.Body.String(), clTestKey) {
		t.Fatalf("asked %v body %s", f.asked, rec.Body)
	}
}

func TestClassicBareMetalLookupAsksForABareMetalServer(t *testing.T) {
	e, f := classicEnv(t)
	if rec := get(e.h, "/classic/bare-metal-servers?ref=1001"); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Join(f.asked, "|") != "bm 1001" {
		t.Fatalf("asked %v", f.asked)
	}
}

func TestClassicLookupWithoutAServerNameIsRefused(t *testing.T) {
	e, f := classicEnv(t)
	rec := get(e.h, "/classic/virtual-servers")
	if rec.Code != http.StatusBadRequest || len(f.asked) != 0 {
		t.Fatalf("%d %s asked %v", rec.Code, rec.Body, f.asked)
	}
	wantErrorCode(t, decodeError(t, rec), "classic-name-invalid")
}

func TestClassicLookupOfAServerThatIsNotThereIs404(t *testing.T) {
	e, f := classicEnv(t)
	f.err = help.Refusals{help.FromError(help.Errorf("classic-not-found", "nope"))}
	rec := get(e.h, "/classic/virtual-servers?ref=nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "classic-not-found")
}

func TestClassicLookupWithNoClassicSettingsIs409(t *testing.T) {
	e := newEnv(t, 0)
	rec := get(e.h, "/classic/virtual-servers?ref=web01")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantErrorCode(t, decodeError(t, rec), "source-not-configured")
}
