package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestlink"
	"github.com/neil1taylor/vsphere-2-vpc/internal/guestrecv"
)

// StartAgentReceiver starts the receiver of an agent move in the background on the worker (`v2v-reader receive`) and returns
// its certificate fingerprint and listen address once it answers. The job goes to the receiver on stdin and holds no secret:
// the receiver makes its own key. An earlier receiver on this worker is killed first, so two never write one volume.
func (s *Session) StartAgentReceiver(ctx context.Context, job guestrecv.Job) (guestrecv.Info, error) {
	if job.Dir == "" {
		job.Dir = guestrecv.DefaultDir
	}
	body, err := scripts.ReadFile("scripts/agent-receiver-start.sh")
	if err != nil {
		return guestrecv.Info{}, err
	}
	j, err := json.Marshal(job)
	if err != nil {
		return guestrecv.Info{}, err
	}
	env := envHeader(map[string]string{"JOB_DIR": job.Dir, "LOG_FILE": job.Dir + "/receiver.log"})
	out, err := s.R.RunInput(ctx, env+string(body), strings.NewReader(string(j)))
	if err != nil {
		return guestrecv.Info{}, fmt.Errorf("could not start the receiver for the agent: %w", err)
	}
	var info guestrecv.Info
	if err := json.Unmarshal([]byte(finalLine(out)), &info); err != nil || info.Fingerprint == "" {
		return guestrecv.Info{}, fmt.Errorf("the receiver's answer is unreadable: %q", strings.TrimSpace(out))
	}
	return info, nil
}

func finalLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndex(s, "\n")+1:]
}

// agentCtl gives the receiver one order and returns its JSON answer.
func (s *Session) agentCtl(ctx context.Context, verb string, arg any) (string, error) {
	body, err := scripts.ReadFile("scripts/agent-receiver-ctl.sh")
	if err != nil {
		return "", err
	}
	in := []byte{}
	if arg != nil {
		if in, err = json.Marshal(arg); err != nil {
			return "", err
		}
	}
	out, err := s.R.RunInput(ctx, envHeader(map[string]string{"VERB": verb})+string(body), strings.NewReader(string(in)))
	if err != nil {
		return "", fmt.Errorf("the receiver refused %s: %w", verb, err)
	}
	return out, nil
}

// AllowAgent admits the agent whose certificate has this fingerprint, and no other.
func (s *Session) AllowAgent(ctx context.Context, fingerprint string) error {
	_, err := s.agentCtl(ctx, "allow", map[string]string{"fingerprint": fingerprint})
	return err
}

// WaitAgent waits until the agent has opened its control stream to the receiver.
func (s *Session) WaitAgent(ctx context.Context, wait time.Duration) error {
	_, err := s.agentCtl(ctx, "wait", map[string]int{"ms": int(wait / time.Millisecond)})
	return err
}

// AgentStart gives the agent a command; one runs at a time.
func (s *Session) AgentStart(ctx context.Context, cmd guestlink.Command) error {
	_, err := s.agentCtl(ctx, "start", cmd)
	return err
}

// AgentStatus is the state of the agent's command, with the confirmed bytes of each disk filled in by the receiver.
func (s *Session) AgentStatus(ctx context.Context) (guestlink.Status, error) {
	out, err := s.agentCtl(ctx, "status", nil)
	if err != nil {
		return guestlink.Status{}, err
	}
	var st guestrecv.StatusJSON
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return guestlink.Status{}, fmt.Errorf("the receiver's status is unreadable: %w", err)
	}
	return guestlink.Status{Running: st.Running, Error: st.Error, Report: st.Report}, nil
}

// StopAgentReceiver zeroes what lies after each disk on its volume, flushes and closes the volumes and ends the receiver. It
// returns the bytes zeroed after each disk.
func (s *Session) StopAgentReceiver(ctx context.Context) ([]uint64, error) {
	out, err := s.agentCtl(ctx, "stop", nil)
	if err != nil {
		return nil, err
	}
	var res guestrecv.StopResult
	if err := json.Unmarshal([]byte(finalLine(out)), &res); err != nil {
		return nil, fmt.Errorf("the receiver's answer to a stop is unreadable: %w", err)
	}
	return res.Cleared, nil
}
