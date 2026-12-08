package store

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/vsphere"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

func TestRecordSaveLoad(t *testing.T) {
	s := NewFileStore(t.TempDir())
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	want := Record{
		ID:      "move-1",
		Plan:    plan.Plan{Version: 1, VM: plan.Source{Name: "web1"}, Mode: plan.ModeCold},
		Steps:   []Step{{Name: "1-check", Start: t0, End: t0.Add(time.Second)}, {Name: "2-copy", Start: t0, Err: "boom"}},
		Passes:  []Pass{{Disk: "disk0", Bytes: 1 << 30, Start: t0, End: t0.Add(10 * time.Second), Rate: 107374182.4}},
		Ledger:  Ledger{Entries: []Entry{{Type: "volume", Name: "v2v-move-1-disk0", ID: "vol-1", State: EntryCreated, Time: t0}}},
		Outcome: Outcome{Status: StatusFailed, Error: "boom", FailedStep: "2-copy"},
	}
	if err := s.SaveRecord(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadRecord("move-1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("record changed:\n got %+v\nwant %+v", got, want)
	}
	ids, err := s.ListRecords()
	if err != nil || len(ids) != 1 {
		t.Fatalf("list: %v %v", ids, err)
	}
}

func TestLoadRecordUnknownAndBadID(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if _, err := s.LoadRecord("nope"); err == nil {
		t.Error("missing record loaded")
	}
	if err := s.SaveRecord(Record{ID: "../x"}); err == nil {
		t.Error("bad id saved")
	}
}

func TestSaveLogWritesAFileInTheMovesFolder(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if err := s.SaveLog("m1", "convert.log", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	p, err := s.LogPath("m1", "convert.log")
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "hello" {
		t.Fatalf("%q %v", b, err)
	}
	if filepath.Base(filepath.Dir(p)) != "m1" {
		t.Fatalf("path %s", p)
	}
	if err := s.SaveLog("../x", "convert.log", nil); err == nil {
		t.Fatal("a bad move id must be refused")
	}
}

func TestKeyFileIsMode0600RoundTripsAndIsDeleted(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if _, err := s.LoadKey("m1"); err == nil {
		t.Fatal("a key that was never saved loaded")
	}
	if err := s.SaveKey("m1", []byte("PEM-BYTES")); err != nil {
		t.Fatal(err)
	}
	p, _ := s.LogPath("m1", "worker.key")
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	if got, err := s.LoadKey("m1"); err != nil || string(got) != "PEM-BYTES" {
		t.Fatalf("%q %v", got, err)
	}
	if err := s.DeleteKey("m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("key file still there: %v", err)
	}
	if err := s.DeleteKey("m1"); err != nil {
		t.Fatalf("deleting a missing key must not fail: %v", err)
	}
}

func TestTokenFileIsMode0600RoundTripsAndIsDeleted(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if err := s.SaveToken("m1", "tok"); err != nil {
		t.Fatal(err)
	}
	p, _ := s.LogPath("m1", "ticket.token")
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", fi, err)
	}
	if got, err := s.LoadToken("m1"); err != nil || got != "tok" {
		t.Fatalf("%q %v", got, err)
	}
	if err := s.DeleteToken("m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadToken("m1"); err == nil {
		t.Fatal("deleted token loaded")
	}
}

func TestRecordRoundTripsWarmState(t *testing.T) {
	s := NewFileStore(t.TempDir())
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	want := Record{
		ID:   "w1",
		Step: "6-copy",
		Warm: &Warm{
			LastSnapshot: &vsphere.MoveSnapshot{VM: "app", Moref: "vm-1", Name: "v2v-w1-3", MoveID: "w1",
				Disks: []vsphere.SnapshotDisk{{Key: 2000, File: "[ds] app/app-000001.vmdk", CapacityBytes: 1 << 30}}},
			Passes: 3, NextPassAt: t0.Add(time.Hour), LastRate: 1.5e8, EnabledTracking: true,
			Stop:       &Stop{Method: "guest-shutdown", Started: t0, Answered: t0.Add(90 * time.Second)},
			Switchover: "catching-up",
		},
		Attachments:     map[string]string{"root": "att-1"},
		Snapshot:        &vsphere.MoveSnapshot{VM: "app", Moref: "vm-1", Name: "v2v-w1", MoveID: "w1"},
		EnabledTracking: true, ResetRegistration: "sles", ConvertStarted: true,
	}
	if err := s.SaveRecord(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadRecord("w1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("warm state changed:\n got %+v\nwant %+v", got, want)
	}
	if got.Warm.Stop.Answered.Sub(got.Warm.Stop.Started) != 90*time.Second {
		t.Fatal("the measured stop is Answered minus Started")
	}
}

func TestRequestFilesAreAbsentUntilSet(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if ok, err := s.Request("m1", "switchover"); err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	if err := s.SetRequest("m1", "switchover"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Request("m1", "switchover"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if ok, _ := s.Request("m1", "cancel"); ok {
		t.Fatal("cancel must be independent of switchover")
	}
	p, _ := s.LogPath("m1", "switchover")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("the request file must be named exactly switchover in the move folder: %v", err)
	}
	for _, bad := range []string{"", "other", "../cancel", "worker.key"} {
		if err := s.SetRequest("m1", bad); err == nil {
			t.Errorf("SetRequest accepted %q", bad)
		}
		if _, err := s.Request("m1", bad); err == nil {
			t.Errorf("Request accepted %q", bad)
		}
	}
}

func TestClearRequestRemovesTheFileAndToleratesNone(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if err := s.ClearRequest("m1", "switchover"); err != nil {
		t.Fatalf("clearing a request that was never made: %v", err)
	}
	if err := s.SetRequest("m1", "switchover"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearRequest("m1", "switchover"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Request("m1", "switchover"); err != nil || ok {
		t.Fatalf("the request is still there: %v %v", ok, err)
	}
	if err := s.ClearRequest("m1", "worker.key"); err == nil {
		t.Fatal("ClearRequest must refuse a name that is not a request")
	}
}

func TestRecordRoundTripsWarmCheckState(t *testing.T) {
	s := NewFileStore(t.TempDir())
	want := Record{ID: "w2", Warm: &Warm{Checked: true, FullCopyNext: true,
		InFlight: &vsphere.MoveSnapshot{VM: "app", Moref: "snapshot-4", Name: "v2v-w2-4", MoveID: "w2"}}}
	if err := s.SaveRecord(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadRecord("w2")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Warm, want.Warm) {
		t.Fatalf("got %+v want %+v", got.Warm, want.Warm)
	}
}

func TestAppendLogKeepsOrderAndMode0600(t *testing.T) {
	s := NewFileStore(t.TempDir())
	for _, l := range []string{"first", "second", "third"} {
		if err := s.AppendLog("m1", l); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ReadLog("m1")
	if err != nil || got != "first\nsecond\nthird\n" {
		t.Fatalf("log = %q, err %v", got, err)
	}
	p, _ := s.LogPath("m1", "log")
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log mode: %v, err %v", fi, err)
	}
	if _, err := s.ReadLog("none"); err == nil {
		t.Fatal("a move with no log must give an error")
	}
	if err := s.AppendLog("../x", "a"); err == nil {
		t.Fatal("a bad id must be refused")
	}
}

func TestSavedPlanRoundTrips(t *testing.T) {
	dir := t.TempDir()
	s := NewFileStore(dir)
	want := SavedPlan{ID: "p1", Created: time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC), CreatedBy: "a@b.c (IBMid-1)",
		Plan:     plan.Plan{Mode: "warm"},
		Warnings: []help.Message{help.New("move-cancelled")}}
	if err := s.SavePlan(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadPlan("p1")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, err %v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "plans", "p1.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("plan file: %v, err %v", fi, err)
	}
	if _, err := s.LoadPlan("nope"); err == nil {
		t.Fatal("unknown plan must give an error")
	}
}

func TestListPlansNewestFirst(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if got, err := s.ListPlans(); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %v, %v", got, err)
	}
	base := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	for i, id := range []string{"old", "newest", "mid"} {
		at := []time.Duration{0, 2, 1}[i] * time.Hour
		if err := s.SavePlan(SavedPlan{ID: id, Created: base.Add(at)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListPlans()
	if err != nil || len(got) != 3 || got[0].ID != "newest" || got[1].ID != "mid" || got[2].ID != "old" {
		t.Fatalf("order: %+v, err %v", got, err)
	}
}

func TestPlanIDWithSlashRefused(t *testing.T) {
	dir := t.TempDir()
	s := NewFileStore(dir)
	for _, id := range []string{"a/b", "../x", "", ".hidden"} {
		if err := s.SavePlan(SavedPlan{ID: id}); err == nil {
			t.Errorf("SavePlan(%q) must be refused", id)
		}
		if _, err := s.LoadPlan(id); err == nil {
			t.Errorf("LoadPlan(%q) must be refused", id)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x.json")); err == nil {
		t.Fatal("a file escaped the plans folder")
	}
}

func TestRecordStartedByRoundTrips(t *testing.T) {
	s := NewFileStore(t.TempDir())
	if err := s.SaveRecord(Record{ID: "m1", StartedBy: "a@b.c (IBMid-1)"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadRecord("m1")
	if err != nil || got.StartedBy != "a@b.c (IBMid-1)" {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if err := s.SaveRecord(Record{ID: "m2"}); err != nil {
		t.Fatal(err)
	}
	p, _ := s.path("m2")
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "startedBy") {
		t.Fatal("an empty StartedBy must be left out")
	}
}

// A request file holds no secret. A person who runs the command line as root writes it into a folder that v2vd owns,
// and v2vd must be able to read it.
func TestRequestFilesAreReadableByOtherUsers(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	s := NewFileStore(t.TempDir())
	for _, name := range []string{"cancel", "switchover"} {
		if err := s.SetRequest("m1", name); err != nil {
			t.Fatal(err)
		}
		p, _ := s.LogPath("m1", name)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o644 {
			t.Errorf("%s request file has mode %v, want 0644", name, fi.Mode().Perm())
		}
	}
	p, _ := s.LogPath("m1", "worker.key")
	_ = s.SaveKey("m1", []byte("k"))
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("the worker key has mode %v, want 0600", fi.Mode().Perm())
	}
}

func TestListRecordsReportsTheFoldersItCannotRead(t *testing.T) {
	dir := t.TempDir()
	s := NewFileStore(dir)
	if err := s.SaveRecord(Record{ID: "good"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "moves", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "moves", "broken"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "moves", "broken", "record.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, skipped, err := s.ListRecordsReport()
	if err != nil || len(recs) != 1 || recs[0].ID != "good" {
		t.Fatalf("records %+v, err %v", recs, err)
	}
	if len(skipped) != 1 || skipped[0].ID != "broken" || skipped[0].Err == nil {
		t.Fatalf("skipped %+v: want only the folder whose record exists but cannot be read", skipped)
	}
	if recs, err := s.ListRecords(); err != nil || len(recs) != 1 {
		t.Fatalf("ListRecords %+v %v", recs, err)
	}
}

func TestBareMetalServerHoursRunFromTheOrderToTheDeleteOrNow(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	b := BareMetalRecord{Ordered: t0, HourlyUSD: 2.5, HourlyKnown: true}
	now := t0.Add(90 * time.Minute)
	if h := b.ServerHours(now); h != 1.5 {
		t.Fatalf("hours %v", h)
	}
	if usd, ok := b.EstimatedUSD(now); !ok || usd != 3.75 {
		t.Fatalf("cost %v %v", usd, ok)
	}
	b.Deleted = t0.Add(2 * time.Hour)
	if h := b.ServerHours(now.Add(10 * time.Hour)); h != 2 {
		t.Fatalf("a deleted server kept billing: %v", h)
	}
	if h := (BareMetalRecord{}).ServerHours(now); h != 0 {
		t.Fatalf("a server never ordered billed %v hours", h)
	}
	if _, ok := (BareMetalRecord{Ordered: t0}).EstimatedUSD(now); ok {
		t.Fatal("a cost was given with no known price")
	}
}
