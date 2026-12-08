package moves

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/engine"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestrecv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

type scriptRunner struct {
	mu     sync.Mutex
	inputs []string
	reply  string
}

func (r *scriptRunner) Run(ctx context.Context, script string) (string, error) {
	return r.RunInput(ctx, script, strings.NewReader(""))
}

func (r *scriptRunner) RunInput(_ context.Context, _ string, in io.Reader) (string, error) {
	b, _ := io.ReadAll(in)
	r.mu.Lock()
	r.inputs = append(r.inputs, string(b))
	r.mu.Unlock()
	return r.reply, nil
}

func TestTheLiveWorkerStartsTheReceiverForTheEnginesJob(t *testing.T) {
	r := &scriptRunner{reply: `{"fingerprint":"AA:BB","addr":"[::]:9443"}`}
	var w engine.AgentWorker = liveWorker{Session: &worker.Session{R: r}}
	fp, err := w.StartAgentReceiver(context.Background(), engine.AgentReceiver{MoveID: "m-1", Port: 9443,
		Disks: []engine.AgentDisk{{Device: "vdb", Size: 1 << 30}, {Device: "vdc", SkipZeros: true}}, Rehash: true})
	if err != nil || fp != "AA:BB" {
		t.Fatalf("%q %v", fp, err)
	}
	var job guestrecv.Job
	if err := json.Unmarshal([]byte(r.inputs[0]), &job); err != nil {
		t.Fatal(err)
	}
	if job.MoveID != "m-1" || job.Addr != ":9443" || len(job.Disks) != 2 || job.Disks[0].Device != "/dev/vdb" || !job.Disks[1].SkipZeros || !job.Rehash || job.Disks[0].Size != 1<<30 {
		t.Fatalf("job %+v", job)
	}
}

func TestTheLiveWorkerPassesTheAgentsStatusToTheEngine(t *testing.T) {
	r := &scriptRunner{reply: `{"running":true,"error":"x","report":{"pass":3,"final":true}}`}
	var w engine.AgentWorker = liveWorker{Session: &worker.Session{R: r}}
	st, err := w.AgentStatus(context.Background())
	if err != nil || !st.Running || st.Error != "x" || st.Report.Pass != 3 || !st.Report.Final {
		t.Fatalf("%+v %v", st, err)
	}
	if err := w.AgentStart(context.Background(), guestlink.Command{Op: guestlink.OpPass}); err != nil {
		t.Fatal(err)
	}
}

func TestTheClassicEngineIsGivenWhatAnAgentMoveNeeds(t *testing.T) {
	d := classicDeps(&engine.ClassicSource{}, nil, &store.FileStore{}, func(s string) string { return s })
	if d.AgentCutover == nil {
		t.Fatal("an agent move could not stop its source")
	}
	if string(d.Reader) != string(embeddedReader()) {
		t.Fatal("the worker's receiver is not the embedded reader")
	}
}
