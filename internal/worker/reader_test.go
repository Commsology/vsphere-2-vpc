package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
)

func get(t *testing.T, h http.Handler, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/ticket", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestTicketHandlerRefusesWrongToken(t *testing.T) {
	var calls int32
	src := nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) {
		atomic.AddInt32(&calls, 1)
		return nfc.Ticket{}, nil
	})
	h := TicketHandler(src, "0123456789abcdef0123456789abcdef")
	for _, tok := range []string{"", "wrong", "righ", "right2"} {
		if w := get(t, h, tok); w.Code != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", tok, w.Code)
		}
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("a refused request must not mint a ticket")
	}
}

func TestTicketHandlerOneTicketPerRequest(t *testing.T) {
	var n int32
	src := nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) {
		i := atomic.AddInt32(&n, 1)
		return nfc.Ticket{Host: "esx001", Port: 902, SessionID: strings.Repeat("s", int(i)), Service: "vpxa-nfc"}, nil
	})
	h := TicketHandler(src, "0123456789abcdef0123456789abcdef")
	var got []nfc.Ticket
	for i := 0; i < 3; i++ {
		w := get(t, h, "0123456789abcdef0123456789abcdef")
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}
		var tk nfc.Ticket
		if err := json.NewDecoder(w.Body).Decode(&tk); err != nil {
			t.Fatal(err)
		}
		got = append(got, tk)
	}
	if atomic.LoadInt32(&n) != 3 || got[0].SessionID == got[1].SessionID || got[1].SessionID == got[2].SessionID {
		t.Fatalf("calls=%d tickets=%+v", n, got)
	}
	if got[0].Host != "esx001" || got[0].Port != 902 || got[0].Service != "vpxa-nfc" {
		t.Fatalf("ticket = %+v", got[0])
	}
}

func TestTicketHandlerSourceFailureIs502(t *testing.T) {
	src := nfc.TicketFunc(func(context.Context) (nfc.Ticket, error) { return nfc.Ticket{}, context.DeadlineExceeded })
	if w := get(t, TicketHandler(src, "0123456789abcdef0123456789abcdef"), "0123456789abcdef0123456789abcdef"); w.Code != http.StatusBadGateway {
		t.Fatalf("status %d", w.Code)
	}
}

func readerJob() reader.Job {
	return reader.Job{
		Path: "[ds] vm/vm.vmdk", Size: 1 << 30, Whole: true, Device: "/dev/vdb",
		TicketURL: "http://127.0.0.1:8099/ticket", Token: "s3cret-token-value",
		StatusFile: ReaderStatusPath("/dev/vdb"), ESXiHosts: map[string]string{"esx001": "10.0.0.5"},
	}
}

func TestStartReaderSendsJobOnStdinNotArgs(t *testing.T) {
	s, r := newSession(func(string) (string, error) { return "started\n", nil })
	j := readerJob()
	if err := s.StartReader(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if len(r.scripts) != 1 || len(r.inputs) != 1 {
		t.Fatalf("scripts=%d inputs=%d", len(r.scripts), len(r.inputs))
	}
	if strings.Contains(r.scripts[0], j.Token) {
		t.Fatal("the token is in the script, so it would be in argv or a file")
	}
	if !strings.Contains(r.scripts[0], "nohup") || !strings.Contains(r.scripts[0], "/usr/local/bin/v2v-reader") {
		t.Fatalf("script does not nohup the reader:\n%s", r.scripts[0])
	}
	var back reader.Job
	if err := json.Unmarshal([]byte(r.inputs[0]), &back); err != nil {
		t.Fatalf("stdin is not the Job JSON: %v", err)
	}
	if back.Token != j.Token || back.Device != j.Device || back.StatusFile != j.StatusFile {
		t.Fatalf("job on stdin = %+v", back)
	}
}

func TestStartReaderRefusesAStatusFileThatReaderStatusCannotFind(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "started\n", nil })
	j := readerJob()
	j.StatusFile = "/tmp/elsewhere.json"
	if err := s.StartReader(context.Background(), j); err == nil {
		t.Fatal("want error")
	}
}

func TestReaderStatusSurvivesNewSession(t *testing.T) {
	files := map[string]string{}
	statusRE := regexp.MustCompile(`STATUS_FILE='([^']*)'`)
	reply := func(script string) (string, error) {
		m := statusRE.FindStringSubmatch(script)
		if m == nil {
			return "started\n", nil
		}
		return files[m[1]], nil
	}
	first, _ := newSession(reply)
	if err := first.StartReader(context.Background(), readerJob()); err != nil {
		t.Fatal(err)
	}
	files[ReaderStatusPath("vdb")] = `{"Done":false,"BytesRead":4096,"Total":8192}`
	// the control side restarted: a new Session, a new runner, the same worker
	second, _ := newSession(reply)
	st, err := second.ReaderStatus(context.Background(), "/dev/vdb")
	if err != nil || st.BytesRead != 4096 || st.Total != 8192 || st.Done {
		t.Fatalf("status=%+v err=%v", st, err)
	}
	if st, err = second.ReaderStatus(context.Background(), "vdb"); err != nil || st.BytesRead != 4096 {
		t.Fatalf("by short name: status=%+v err=%v", st, err)
	}
}

func TestReaderStatusNotWrittenYet(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.ReaderStatus(context.Background(), "vdb"); err == nil {
		t.Fatal("an empty status file must be an error, not a zero Status")
	}
}
