package export_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/export"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/moves"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var t0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

func rec(id string, started time.Time) store.Record {
	return store.Record{
		ID: id, Started: started, Ended: started.Add(time.Hour),
		Plan:    plan.Plan{Version: 1, Mode: "cold", VM: plan.Source{VCenter: "vc.example", MoRef: "vm-1", Name: "web-" + id}},
		Outcome: store.Outcome{Status: store.StatusSucceeded},
	}
}

func newStore(t *testing.T, recs ...store.Record) *store.FileStore {
	t.Helper()
	st := store.NewFileStore(t.TempDir())
	for _, r := range recs {
		if err := st.SaveRecord(r); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func ident(s string) string { return s }

// read returns the archive's entries by name, in archive order.
func read(t *testing.T, b []byte) (names []string, files map[string][]byte, modes map[string]int64) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	files, modes = map[string][]byte{}, map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		files[h.Name] = data
		modes[h.Name] = h.Mode
	}
}

func manifest(t *testing.T, files map[string][]byte) export.Manifest {
	t.Helper()
	var m export.Manifest
	if err := json.Unmarshal(files["manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func write(t *testing.T, st export.Store, ids []string, redact func(string) string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := export.Write(&buf, st, ids, redact, "v-test", t0); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExportHoldsChosenMovesWithSummaryAndManifest(t *testing.T) {
	st := newStore(t, rec("a", t0), rec("b", t0.Add(time.Minute)), rec("c", t0.Add(2*time.Minute)))
	if err := st.AppendLog("a", "hello"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	n, err := export.Write(&buf, st, []string{"c", "a"}, ident, "v-test", t0)
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	names, files, modes := read(t, buf.Bytes())
	want := []string{"a/record.json", "a/summary.txt", "a/log", "c/record.json", "c/summary.txt", "manifest.json"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("names = %v, want %v", names, want)
	}
	for n, m := range modes {
		if m != 0o600 {
			t.Errorf("%s mode %o", n, m)
		}
	}
	m := manifest(t, files)
	if m.ToolVersion != "v-test" || m.Moves != 2 || !m.ExportedAt.Equal(t0) || len(m.Files) != 5 {
		t.Fatalf("manifest = %+v", m)
	}
	for _, f := range m.Files {
		sum := sha256.Sum256(files[f.Path])
		if f.SHA256 != hex.EncodeToString(sum[:]) || f.Size != int64(len(files[f.Path])) {
			t.Errorf("%s: manifest %+v does not match the archive", f.Path, f)
		}
	}
	if !strings.Contains(string(files["a/summary.txt"]), "a") {
		t.Error("summary empty")
	}
}

func TestExportOfAllAndOfNone(t *testing.T) {
	names, files, _ := read(t, write(t, newStore(t), nil, ident))
	if len(names) != 1 || names[0] != "manifest.json" {
		t.Fatalf("names = %v", names)
	}
	m := manifest(t, files)
	if m.Moves != 0 || len(m.Files) != 0 {
		t.Fatalf("manifest = %+v", m)
	}
	if !strings.Contains(string(files["manifest.json"]), `"files": []`) || !strings.Contains(string(files["manifest.json"]), `"unreadable": []`) {
		t.Errorf("empty lists must be [], got %s", files["manifest.json"])
	}
	names, _, _ = read(t, write(t, newStore(t, rec("a", t0), rec("b", t0)), nil, ident))
	if len(names) != 5 {
		t.Fatalf("all: names = %v", names)
	}
}

func TestExportUnknownIDWritesNothing(t *testing.T) {
	st := newStore(t, rec("a", t0))
	var buf bytes.Buffer
	_, err := export.Write(&buf, st, []string{"a", "nope"}, ident, "v", t0)
	if help.CodeOf(err) != "move-not-found" {
		t.Fatalf("err = %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("wrote %d bytes", buf.Len())
	}
	if _, err := export.Write(&buf, st, nil, nil, "v", t0); err == nil {
		t.Fatal("nil redact accepted")
	}
}

func TestExportNeverHoldsKeyTokenOrRequests(t *testing.T) {
	st := newStore(t, rec("a", t0))
	if err := st.SaveKey("a", []byte("PRIVATE-KEY-BYTES")); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveToken("a", "TICKET-TOKEN-VALUE"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRequest("a", "cancel"); err != nil {
		t.Fatal(err)
	}
	p, _ := st.LogPath("a", "record.json.tmp")
	if err := os.WriteFile(p, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, files, _ := read(t, write(t, st, nil, ident))
	if len(names) != 3 {
		t.Fatalf("names = %v", names)
	}
	for n, d := range files {
		if strings.Contains(string(d), "PRIVATE-KEY-BYTES") || strings.Contains(string(d), "TICKET-TOKEN-VALUE") {
			t.Errorf("%s holds a secret", n)
		}
	}
}

func TestExportRedactsSecretsInEveryFile(t *testing.T) {
	const secret = "pa/ss@w rd"
	redact := func(s string) string { return strings.ReplaceAll(s, secret, "****") }
	r := rec("a", t0)
	r.Warnings = []string{"login with " + secret + " failed"}
	st := newStore(t, r)
	if err := st.AppendLog("a", "using "+secret); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveLog("a", "convert.log", []byte("convert "+secret)); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveLog("a", "io.log", []byte("io "+secret)); err != nil {
		t.Fatal(err)
	}
	_, files, _ := read(t, write(t, st, nil, redact))
	for _, n := range []string{"a/record.json", "a/summary.txt", "a/log", "a/convert.log", "a/io.log"} {
		d := string(files[n])
		if strings.Contains(d, secret) {
			t.Errorf("%s holds the secret", n)
		}
		if !strings.Contains(d, "****") {
			t.Errorf("%s has no ****", n)
		}
	}
	m := manifest(t, files)
	for _, f := range m.Files {
		sum := sha256.Sum256(files[f.Path])
		if f.SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("%s checksum is not of the redacted bytes", f.Path)
		}
	}
}

func TestExportListsUnreadableFolders(t *testing.T) {
	st := newStore(t, rec("a", t0))
	p, _ := st.LogPath("bad", "record.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, files, _ := read(t, write(t, st, nil, ident))
	m := manifest(t, files)
	if m.Moves != 1 || len(m.Unreadable) != 1 || !strings.HasPrefix(m.Unreadable[0], "bad") {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestExportOfRunningMoveReadsWholeFiles(t *testing.T) {
	st := newStore(t, rec("a", t0))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := rec("a", t0)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			r.Warnings = append(r.Warnings[:0], strings.Repeat("w", 200+i%50))
			_ = st.SaveRecord(r)
			_ = st.AppendLog("a", "line")
		}
	}()
	for i := 0; i < 50; i++ {
		_, files, _ := read(t, write(t, st, nil, ident))
		var r store.Record
		if err := json.Unmarshal(files["a/record.json"], &r); err != nil {
			t.Fatalf("round %d: record.json is not valid JSON: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
}

func TestFileName(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 30, 5, 0, time.FixedZone("x", 3600))
	if got := export.FileName(nil, now); got != "v2v-records-20261126T073005Z.tar.gz" {
		t.Error(got)
	}
	if got := export.FileName([]string{"m1"}, now); got != "v2v-record-m1-20261126T073005Z.tar.gz" {
		t.Error(got)
	}
	if got := export.FileName([]string{"m1", "m2"}, now); got != "v2v-records-20261126T073005Z.tar.gz" {
		t.Error(got)
	}
}

func TestSummaryOfColdWarmAndVeeamMove(t *testing.T) {
	cold := rec("cold-1", t0)
	cold.StartedBy = "ann@example.com (IBMid-1)"
	cold.Steps = []store.Step{
		{Name: "snapshot", Start: t0, End: t0.Add(30 * time.Second)},
		{Name: "copy", Start: t0.Add(30 * time.Second), End: t0.Add(10 * time.Minute), Err: "boom"},
	}
	cold.Passes = []store.Pass{{Disk: "disk0", Bytes: 1 << 30, Start: t0, End: t0.Add(10 * time.Second), Rate: 107374182.4}}
	cold.Ledger.Entries = []store.Entry{{Type: "volume", Name: "v2v-vol", ID: "r010-1", State: store.EntryKept, Time: t0}}
	cold.Outcome = store.Outcome{Status: store.StatusFailed, FailedStep: "copy", Error: "boom", ErrorCode: "step-copy-convert-failed"}
	cold.Warnings = []string{"a warning"}
	cold.Notes = []string{"a note"}

	warm := rec("warm-1", t0)
	warm.Plan.Mode = "warm"
	warm.Warm = &store.Warm{Passes: 2, Stop: &store.Stop{Method: "guest", Started: t0.Add(50 * time.Minute), Answered: t0.Add(55 * time.Minute)}}
	warm.Passes = []store.Pass{
		{Pass: 1, Disk: "disk0", Bytes: 2 << 30, Start: t0, End: t0.Add(20 * time.Second), Rate: 1e8},
		{Pass: 2, Disk: "disk0", Bytes: 1 << 20, Start: t0.Add(40 * time.Minute), End: t0.Add(40*time.Minute + 5*time.Second), Rate: 2e5},
	}

	vee := rec("vee-1", t0)
	vee.Plan.Kind = plan.SourceVeeam
	vee.Plan.Backup = &plan.Backup{Machine: "db01", RestorePoint: plan.RestorePoint{ID: "rp-9", Type: "Full"}}

	for _, r := range []store.Record{cold, warm, vee} {
		got := export.Summary(r)
		golden := filepath.Join("testdata", r.ID+".summary.txt")
		if *update {
			if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s summary differs from %s:\n%s", r.ID, golden, got)
		}
	}
	if _, ok := moves.MeasuredStop(warm); !ok {
		t.Fatal("warm fixture has no measured stop")
	}
}

func TestExportOfAllUsesFolderNameNotRecordID(t *testing.T) {
	st := newStore(t, rec("a", t0), rec("b", t0.Add(time.Minute)))
	// folder a now holds a record that claims to be b, and folder c holds one with no id
	p, _ := st.LogPath("a", "record.json")
	r := rec("b", t0)
	b, _ := json.Marshal(r)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ = st.LogPath("c", "record.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"outcome":{"status":"running"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	n, err := export.Write(&buf, st, nil, ident, "v", t0)
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	names, _, _ := read(t, buf.Bytes())
	seen := map[string]int{}
	for _, n := range names {
		seen[n]++
	}
	for _, want := range []string{"a/record.json", "b/record.json", "c/record.json"} {
		if seen[want] != 1 {
			t.Errorf("%s appears %d times in %v", want, seen[want], names)
		}
	}
}

func TestSummaryOfAnOVAMoveShowsNoQuery(t *testing.T) {
	rec := store.Record{ID: "m1", Plan: plan.Plan{Kind: plan.SourceOVA, OVA: &plan.OVA{URL: "https://s3.example/b/web01.ova?X-Amz-Signature=SECRET123"}}}
	got := export.Summary(rec)
	if strings.Contains(got, "SECRET123") || !strings.Contains(got, "OVA file https://s3.example/b/web01.ova") {
		t.Fatalf("%s", got)
	}
}

func TestSummaryNamesHyperVSource(t *testing.T) {
	r := rec("hv-1", t0)
	r.Plan.Kind = plan.SourceHyperV
	r.Plan.HyperV = &plan.HyperV{VM: "web01", Host: "hv1.example.com"}
	got := export.Summary(r)
	if !strings.Contains(got, "Source:     Hyper-V VM web01 (hv1.example.com)") {
		t.Errorf("summary does not name the Hyper-V source:\n%s", got)
	}
	if strings.Contains(got, "vSphere") {
		t.Errorf("a Hyper-V move is called vSphere:\n%s", got)
	}
}

func TestExportOfAnOVAMoveHoldsTheLinkWithoutQueryUserinfoOrFragmentInEveryFile(t *testing.T) {
	const link = "https://admin:PASSWORD99@s3.example/b/web01.ova?sig=SECRET123&X-Amz-Expires=3600#FRAG456"
	r := rec("a", t0)
	r.Plan.Kind = plan.SourceOVA
	r.Plan.OVA = &plan.OVA{URL: link}
	r.Warnings = []string{"fetching " + link + " failed"}
	st := newStore(t, r)
	if err := st.AppendLog("a", "get "+link); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveLog("a", "convert.log", []byte("from "+link+" ok")); err != nil {
		t.Fatal(err)
	}
	_, files, _ := read(t, write(t, st, nil, ident))
	for n, d := range files {
		for _, bad := range []string{"SECRET123", "PASSWORD99", "FRAG456", "X-Amz-Expires", "admin:"} {
			if strings.Contains(string(d), bad) {
				t.Errorf("%s holds %q:\n%s", n, bad, d)
			}
		}
	}
	if !strings.Contains(string(files["a/record.json"]), "https://s3.example/b/web01.ova") {
		t.Errorf("record.json lost the link without its query:\n%s", files["a/record.json"])
	}
	for _, f := range manifest(t, files).Files {
		sum := sha256.Sum256(files[f.Path])
		if f.SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("%s checksum is not of the redacted bytes", f.Path)
		}
	}
}

func TestSummaryNamesOpenShiftVirtualizationSource(t *testing.T) {
	r := rec("oc-1", t0)
	r.Plan.Kind = plan.SourceOCPV
	r.Plan.OCPV = &plan.OCPV{Namespace: "v2v-b17", VM: "web01"}
	got := export.Summary(r)
	if !strings.Contains(got, "Source:     OpenShift Virtualization VM web01 (namespace v2v-b17)") {
		t.Errorf("summary does not name the OpenShift Virtualization source:\n%s", got)
	}
	if strings.Contains(got, "vSphere") {
		t.Errorf("an OpenShift Virtualization move is called vSphere:\n%s", got)
	}
}

func withSource(r store.Record, name string) store.Record {
	r.Source = &store.SourceRef{Name: name, Kind: "vsphere", Address: "https://vc-" + name + ".example.com/sdk"}
	return r
}

func TestSummaryNamesTheSourceOfAMove(t *testing.T) {
	r := withSource(rec("s1", t0), "london-vc")
	r.Plan.VM.Name = "web01"
	if got := export.Summary(r); !strings.Contains(got, "Source:     vSphere VM web01 (source london-vc, https://vc-london-vc.example.com/sdk, vm-1)\n") {
		t.Errorf("summary:\n%s", got)
	}
	h := withSource(rec("s2", t0), "hv1")
	h.Plan.Kind = plan.SourceHyperV
	h.Plan.HyperV = &plan.HyperV{VM: "hvvm", Host: "hv1.example"}
	if got := export.Summary(h); !strings.Contains(got, "Hyper-V VM hvvm (hv1.example) (source hv1, https://vc-hv1.example.com/sdk)\n") {
		t.Errorf("summary:\n%s", got)
	}
}

func TestSummaryOfARecordBeforeSeveralSourcesSaysSo(t *testing.T) {
	r := rec("old", t0)
	r.Plan.VM.Name = "web01"
	if got := export.Summary(r); !strings.Contains(got, "Source:     vSphere VM web01 (source: (before several sources), vc.example, vm-1)\n") {
		t.Errorf("summary:\n%s", got)
	}
	v := rec("old2", t0)
	v.Plan.Kind = plan.SourceVeeam
	v.Plan.Backup = &plan.Backup{Machine: "db01", RestorePoint: plan.RestorePoint{ID: "rp-9"}}
	if got := export.Summary(v); !strings.Contains(got, "restore point rp-9 (source: (before several sources))\n") {
		t.Errorf("summary:\n%s", got)
	}
}

func TestManifestListsEachMovesSourceAndAnOldRecordStillExports(t *testing.T) {
	st := newStore(t, withSource(rec("a", t0), "london-vc"), rec("b", t0))
	_, files, _ := read(t, write(t, st, nil, ident))
	m := manifest(t, files)
	if len(m.MoveList) != 2 || m.MoveList[0] != (export.MoveEntry{ID: "a", Source: "london-vc"}) ||
		m.MoveList[1] != (export.MoveEntry{ID: "b", Source: "(before several sources)"}) {
		t.Errorf("move list %+v", m.MoveList)
	}
	if len(files["b/summary.txt"]) == 0 {
		t.Error("old record not exported")
	}
}

func TestExportBySourceKeepsOnlyThatSourcesMovesAndIdsStillWork(t *testing.T) {
	st := newStore(t, withSource(rec("a", t0), "london-vc"), withSource(rec("b", t0), "paris-vc"), withSource(rec("c", t0), "london-vc"))
	keep := func(r store.Record) bool { return r.Source != nil && r.Source.Name == "london-vc" }
	var buf bytes.Buffer
	n, err := export.WriteWhere(&buf, st, nil, keep, ident, "v", t0)
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	_, files, _ := read(t, buf.Bytes())
	if files["b/record.json"] != nil || files["a/record.json"] == nil || files["c/record.json"] == nil {
		t.Errorf("files %v", len(files))
	}
	buf.Reset()
	if n, err = export.WriteWhere(&buf, st, []string{"a", "b"}, keep, ident, "v", t0); err != nil || n != 1 {
		t.Fatalf("ids with source: %d %v", n, err)
	}
	if _, err = export.WriteWhere(&buf, st, []string{"nope"}, keep, ident, "v", t0); help.CodeOf(err) != "move-not-found" {
		t.Errorf("unknown id: %v", err)
	}
}

func TestSourceLinesPassThroughTheFilter(t *testing.T) {
	st := newStore(t, withSource(rec("a", t0), "london-vc"))
	hide := func(s string) string { return strings.ReplaceAll(s, "london-vc", "****") }
	_, files, _ := read(t, write(t, st, nil, hide))
	if strings.Contains(string(files["a/summary.txt"]), "london-vc") || strings.Contains(string(files["manifest.json"]), "london-vc") {
		t.Errorf("not filtered:\n%s\n%s", files["a/summary.txt"], files["manifest.json"])
	}
}

// bmRec is a finished bare metal move whose server was kept after a failure and then deleted.
func bmRec(id string) store.Record {
	r := rec(id, t0)
	hours := 2
	r.Plan.Target = plan.Target{Kind: plan.TargetBareMetal, Profile: "mx3d-metal-16x128", StockImage: "ibm-ubuntu-24-04-6-minimal-amd64-1",
		BareMetal: &plan.BareMetalTarget{NICDriver: plan.NICSameKernel, KeepFailedHours: &hours,
			Disks: []plan.BareMetalDisk{{DiskKey: 2000, Drive: 0, DriveGB: 480}, {DiskKey: 2001, Drive: 1, DriveGB: 3200}}}}
	r.Plan.Disks = []plan.Disk{{Key: 2000, Name: "disk0", Role: plan.RoleBoot}, {Key: 2001, Name: "disk1"}}
	r.BareMetal = &store.BareMetalRecord{
		ServerID: "bm-1", Profile: "mx3d-metal-16x128", ImageName: "ibm-ubuntu-24-04-6-minimal-amd64-1", Licence: "ibm",
		HourlyUSD: 2.5, HourlyKnown: true, Ordered: t0, Running: t0.Add(15 * time.Minute), Deleted: t0.Add(3 * time.Hour),
		Drives:      []store.BareMetalDrive{{Path: "/dev/nvme0n1", SizeBytes: 480e9}, {Path: "/dev/nvme1n1", SizeBytes: 3200e9}},
		Driver:      &store.DriverRecord{Mode: "same-kernel", KernelBefore: "6.8.0-1", BootKernel: "6.8.0-1", Packages: []store.DriverPackage{{Name: "linux-modules-extra-6.8.0-1", Version: "6.8.0-1.1", File: "x.deb"}}},
		RAMRetried:  true,
		ConsolePath: store.ConsoleFile, PromptSeen: true, DriverLoadSeen: true,
		FailedAt: t0.Add(2 * time.Hour), DeleteAt: t0.Add(4 * time.Hour),
	}
	return r
}

func TestSummaryOfABareMetalMoveHasItsFacts(t *testing.T) {
	got := export.SummaryAt(bmRec("bm-1"), t0.Add(10*time.Hour))
	for _, want := range []string{
		"Target:     bare metal server, profile mx3d-metal-16x128, image ibm-ubuntu-24-04-6-minimal-amd64-1, licence ibm",
		"Server:     bm-1, ordered 2026-11-20T10:00:00Z, running 2026-11-20T10:15:00Z, deleted 2026-11-20T13:00:00Z",
		"Cost:       USD 2.50 an hour, 3.00 server-hours, estimated USD 7.50",
		"disk0 on drive 0 (/dev/nvme0n1, 480 GB)",
		"disk1 on drive 1 (/dev/nvme1n1, 3200 GB)",
		"Driver step: same-kernel, kernel before 6.8.0-1, boots 6.8.0-1; added linux-modules-extra-6.8.0-1 6.8.0-1.1",
		"Run from RAM: needed its retry",
		"Restarted during copy: no",
		"Console:    console.log; login prompt seen: yes; ionic load seen: yes",
		"Kept until: 2026-11-20T14:00:00Z",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary lacks %q:\n%s", want, got)
		}
	}
}

func TestSummaryOfAVirtualServerMoveHasNoBareMetalLines(t *testing.T) {
	got := export.Summary(rec("a", t0))
	for _, bad := range []string{"Target:", "Server:", "Cost:", "Driver step", "Kept until"} {
		if strings.Contains(got, bad) {
			t.Errorf("summary holds %q:\n%s", bad, got)
		}
	}
}

func TestManifestHoldsABareMetalMovesFactsAndNothingForOthers(t *testing.T) {
	const secret = "pa/ss@w rd"
	redact := func(s string) string { return strings.ReplaceAll(s, secret, "****") }
	b := bmRec("b")
	b.BareMetal.Driver.Packages[0].Name = "pkg-" + secret
	st := newStore(t, rec("a", t0), b)
	raw := write(t, st, nil, redact)
	_, files, _ := read(t, raw)
	if strings.Contains(string(files["manifest.json"]), secret) {
		t.Fatal("the manifest holds the secret")
	}
	m := manifest(t, files)
	if m.MoveList[0].BareMetal != nil || m.MoveList[0].Target != "" {
		t.Errorf("a virtual server move has bare metal facts: %+v", m.MoveList[0])
	}
	f := m.MoveList[1].BareMetal
	if m.MoveList[1].Target != "bare-metal" || f == nil {
		t.Fatalf("entry %+v", m.MoveList[1])
	}
	if f.Profile != "mx3d-metal-16x128" || f.ServerID != "bm-1" || f.Licence != "ibm" || f.HourlyUSD != 2.5 || f.ServerHours != 3 ||
		f.EstimatedUSD != 7.5 || !f.RAMRetried || f.RestartedDuringCopy || !f.PromptSeen || !f.DriverLoadSeen ||
		f.ConsolePath != "console.log" || f.DriverMode != "same-kernel" || len(f.Drives) != 2 || f.Drives[1].Drive != 1 || f.Drives[1].Path != "/dev/nvme1n1" ||
		len(f.DriverPackages) != 1 || f.KeptUntil.IsZero() {
		t.Errorf("facts %+v", f)
	}
}

// reusedRec is a move that reinitialized a server that already existed: nothing was ordered, so it bills no server-hours.
func reusedRec(id string) store.Record {
	r := bmRec(id)
	r.Plan.Target.BareMetal.ReuseServer = "v2v-lab-bm"
	r.BareMetal.Reused = true
	r.BareMetal.Ordered, r.BareMetal.Deleted = time.Time{}, time.Time{}
	r.BareMetal.FailedAt, r.BareMetal.DeleteAt = time.Time{}, time.Time{}
	return r
}

func TestSummaryOfAMoveOnAReusedServerSaysItWasNotOrderedAndAddsNoServerHoursOfItsOwn(t *testing.T) {
	got := export.SummaryAt(reusedRec("bm-2"), t0.Add(10*time.Hour))
	for _, want := range []string{
		"Server:     bm-1, reused: the server already existed, so the move did not order it and the tool never deletes it",
		"Cost:       the server already exists and bills whether or not this move runs, so this move adds no server-hours of its own (0.00 server-hours)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "billed from the order until the delete") || strings.Contains(got, "ordered 0001") {
		t.Errorf("summary talks of an order:\n%s", got)
	}
}

func TestManifestMarksAReusedServer(t *testing.T) {
	st := newStore(t, bmRec("a"), reusedRec("b"))
	raw := write(t, st, nil, func(s string) string { return s })
	_, files, _ := read(t, raw)
	m := manifest(t, files)
	if len(m.MoveList) != 2 || m.MoveList[0].BareMetal.Reused || !m.MoveList[1].BareMetal.Reused || m.MoveList[1].BareMetal.ServerHours != 0 {
		t.Fatalf("manifest %s", files["manifest.json"])
	}
}
