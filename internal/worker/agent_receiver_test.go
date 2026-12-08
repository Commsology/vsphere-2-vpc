package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestrecv"
)

func TestStartAgentReceiverGivesTheJobOnStdinAndReturnsTheFingerprint(t *testing.T) {
	s, r := newSession(func(string) (string, error) {
		return "{\"fingerprint\":\"AA:BB\",\"addr\":\"[::]:9443\"}\n", nil
	})
	job := guestrecv.Job{MoveID: "m-1", Addr: ":9443", Disks: []guestrecv.DiskJob{{Device: "/dev/vdb"}, {Device: "/dev/vdc", SkipZeros: true}}}
	info, err := s.StartAgentReceiver(context.Background(), job)
	if err != nil || info.Fingerprint != "AA:BB" {
		t.Fatalf("%+v %v", info, err)
	}
	var got guestrecv.Job
	if err := json.Unmarshal([]byte(r.inputs[0]), &got); err != nil || got.MoveID != "m-1" || len(got.Disks) != 2 || !got.Disks[1].SkipZeros {
		t.Fatalf("stdin %q", r.inputs[0])
	}
	if !strings.Contains(r.last(), "receive") {
		t.Fatal("the start script does not start the receiver")
	}
}

func TestAStartThatFailsNamesTheReceiver(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "", errors.New("exit 1") })
	if _, err := s.StartAgentReceiver(context.Background(), guestrecv.Job{MoveID: "m"}); err == nil || !strings.Contains(err.Error(), "receiver") {
		t.Fatalf("err %v", err)
	}
}

func TestAgentCommandsGoThroughCtlWithTheirVerb(t *testing.T) {
	var verbs []string
	s, r := newSession(func(script string) (string, error) {
		for _, line := range strings.Split(script, "\n") {
			if v, ok := strings.CutPrefix(line, "VERB='"); ok {
				verbs = append(verbs, strings.TrimSuffix(v, "'"))
			}
		}
		if strings.Contains(script, "VERB='status'") {
			return `{"running":true,"report":{"pass":2,"bytes":5,"took":0,"disks":[{"disk":0,"bytesCopied":9,"pass":2,"tracker":"tracking"}]}}`, nil
		}
		if strings.Contains(script, "VERB='stop'") {
			return `{"cleared":[1048576,0,2097152]}` + "\n", nil
		}
		return "{}\n", nil
	})
	ctx := context.Background()
	if err := s.AllowAgent(ctx, "CC:DD"); err != nil {
		t.Fatal(err)
	}
	if err := s.WaitAgent(ctx, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := s.AgentStart(ctx, guestlink.Command{Op: guestlink.OpPass}); err != nil {
		t.Fatal(err)
	}
	st, err := s.AgentStatus(ctx)
	if err != nil || !st.Running || st.Report.Pass != 2 || st.Report.Disks[0].BytesCopied != 9 {
		t.Fatalf("%+v %v", st, err)
	}
	cleared, err := s.StopAgentReceiver(ctx)
	if err != nil || len(cleared) != 3 || cleared[0] != 1048576 || cleared[2] != 2097152 {
		t.Fatalf("the stop's answer: %v %v", cleared, err)
	}
	if strings.Join(verbs, ",") != "allow,wait,start,status,stop" {
		t.Fatalf("verbs %v", verbs)
	}
	if r.inputs[0] != `{"fingerprint":"CC:DD"}` || r.inputs[1] != `{"ms":90000}` || r.inputs[2] != `{"op":"pass"}` {
		t.Fatalf("stdin %q", r.inputs)
	}
}

func TestAStatusThatIsNotJSONIsAnError(t *testing.T) {
	s, _ := newSession(func(string) (string, error) { return "garbage", nil })
	if _, err := s.AgentStatus(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}
