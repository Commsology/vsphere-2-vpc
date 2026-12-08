package vpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
)

func TestAdmitsSSHReadsInboundTCPRulesAgainstTheControlAddress(t *testing.T) {
	cases := []struct {
		name  string
		rules []SSHRule
		want  Admit
	}{
		{"no rules", nil, AdmitNo},
		{"any address, port 22", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), RemoteCIDR: "0.0.0.0/0"}}, AdmitYes},
		{"all protocols from anywhere", []SSHRule{{Inbound: true, Protocol: "all", RemoteCIDR: "0.0.0.0/0"}}, AdmitYes},
		{"range holding 22", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(1), PortMax: i64(1024), RemoteCIDR: "10.1.0.0/24"}}, AdmitYes},
		{"the address itself", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), RemoteAddress: "10.1.0.4"}}, AdmitYes},
		{"another subnet", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), RemoteCIDR: "10.2.0.0/24"}}, AdmitNo},
		{"another port", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(443), PortMax: i64(443), RemoteCIDR: "0.0.0.0/0"}}, AdmitNo},
		{"outbound only", []SSHRule{{Inbound: false, Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), RemoteCIDR: "0.0.0.0/0"}}, AdmitNo},
		{"udp", []SSHRule{{Inbound: true, Protocol: "udp", PortMin: i64(22), PortMax: i64(22), RemoteCIDR: "0.0.0.0/0"}}, AdmitNo},
		{"tcp with no ports is every port", []SSHRule{{Inbound: true, Protocol: "tcp", RemoteCIDR: "0.0.0.0/0"}}, AdmitYes},
		{"from a group: membership is not known", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), RemoteGroup: "sg-ctl"}}, AdmitUnknown},
		{"a group rule and a definite one", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), RemoteGroup: "sg-ctl"}, {Inbound: true, Protocol: "all", RemoteCIDR: "10.1.0.0/16"}}, AdmitYes},
	}
	for _, c := range cases {
		if got := AdmitsSSH(c.rules, "10.1.0.4"); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestAdmitsSSHWithAnUnknownAddressCannotRefuseACIDRRule(t *testing.T) {
	rules := []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), RemoteCIDR: "10.2.0.0/24"}}
	if got := AdmitsSSH(rules, ""); got != AdmitUnknown {
		t.Fatalf("got %v", got)
	}
	if got := AdmitsSSH(nil, ""); got != AdmitNo {
		t.Fatalf("no rules admit nothing whatever the address: %v", got)
	}
}

func rulesAPI(t *testing.T, byGroup map[string][]map[string]any) *SDKClient {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/v1/vpcs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"vpcs": []map[string]any{{"id": "vpc-1", "name": "lab-vpc", "default_security_group": map[string]any{"id": "sg-default", "name": "default"}}}})
	})
	mux.HandleFunc("/v1/vpcs/vpc-1", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"id": "vpc-1", "name": "lab-vpc", "default_security_group": map[string]any{"id": "sg-default", "name": "default"}})
	})
	mux.HandleFunc("/v1/security_groups", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"security_groups": []map[string]any{{"id": "sg-default", "name": "default"}, {"id": "sg-ssh", "name": "v2v-ssh"}}})
	})
	for id, rules := range byGroup {
		rules := rules
		mux.HandleFunc("/v1/security_groups/"+id+"/rules", func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]any{"rules": rules}) })
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func tcpRule(remote map[string]any, min, max int) map[string]any {
	return map[string]any{"id": "r", "direction": "inbound", "protocol": "tcp", "port_min": min, "port_max": max, "ip_version": "ipv4", "remote": remote}
}

func TestSDKSSHAdmittedReadsTheRulesOfTheNamedGroupsAndTheDefaultGroup(t *testing.T) {
	c := rulesAPI(t, map[string][]map[string]any{
		"sg-ssh":     {tcpRule(map[string]any{"cidr_block": "10.1.0.0/24"}, 22, 22)},
		"sg-default": {tcpRule(map[string]any{"id": "sg-default", "name": "default"}, 1, 65535)},
	})
	ctx := context.Background()
	if got, err := c.SSHAdmitted(ctx, "lab-vpc", []string{"v2v-ssh"}, "10.1.0.4"); err != nil || got != AdmitYes {
		t.Fatalf("named group: %v %v", got, err)
	}
	if got, err := c.SSHAdmitted(ctx, "lab-vpc", []string{"v2v-ssh"}, "10.9.0.4"); err != nil || got != AdmitNo {
		t.Fatalf("other address: %v %v", got, err)
	}
	if got, err := c.SSHAdmitted(ctx, "lab-vpc", nil, "10.1.0.4"); err != nil || got != AdmitUnknown {
		t.Fatalf("no group means the default group, whose only rule is from a group: %v %v", got, err)
	}
	if _, err := c.SSHAdmitted(ctx, "lab-vpc", []string{"nope"}, "10.1.0.4"); err == nil {
		t.Fatal("an unknown group is an error")
	}
}

func TestAdmitsSSHFromRangeNeedsOneRuleThatHoldsTheWholeRange(t *testing.T) {
	ssh := func(r SSHRule) []SSHRule {
		r.Inbound, r.Protocol, r.PortMin, r.PortMax = true, "tcp", i64(22), i64(22)
		return []SSHRule{r}
	}
	cases := []struct {
		name  string
		rules []SSHRule
		want  Admit
	}{
		{"no rules", nil, AdmitNo},
		{"from anywhere", ssh(SSHRule{}), AdmitYes},
		{"the range itself", ssh(SSHRule{RemoteCIDR: "10.1.0.0/24"}), AdmitYes},
		{"a wider range", ssh(SSHRule{RemoteCIDR: "10.1.0.0/16"}), AdmitYes},
		{"part of the range", ssh(SSHRule{RemoteCIDR: "10.1.0.0/26"}), AdmitUnknown},
		{"another range", ssh(SSHRule{RemoteCIDR: "10.2.0.0/24"}), AdmitNo},
		{"one address in the range", ssh(SSHRule{RemoteAddress: "10.1.0.4"}), AdmitUnknown},
		{"one address outside the range", ssh(SSHRule{RemoteAddress: "10.2.0.4"}), AdmitNo},
		{"from a group", ssh(SSHRule{RemoteGroup: "sg-worker"}), AdmitUnknown},
		{"another port", []SSHRule{{Inbound: true, Protocol: "tcp", PortMin: i64(443), PortMax: i64(443)}}, AdmitNo},
	}
	for _, c := range cases {
		if got := AdmitsSSHFromRange(c.rules, "10.1.0.0/24"); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	if got := AdmitsSSHFromRange(ssh(SSHRule{RemoteCIDR: "10.1.0.0/24"}), "not a range"); got != AdmitUnknown {
		t.Errorf("an unreadable range: got %v want unknown", got)
	}
}

func TestSDKSSHAdmittedFromRangeReadsTheNamedGroups(t *testing.T) {
	c := rulesAPI(t, map[string][]map[string]any{
		"sg-ssh":     {tcpRule(map[string]any{"cidr_block": "10.1.0.0/16"}, 22, 22)},
		"sg-default": {tcpRule(map[string]any{"id": "sg-default", "name": "default"}, 1, 65535)},
	})
	ctx := context.Background()
	if got, err := c.SSHAdmittedFromRange(ctx, "lab-vpc", []string{"v2v-ssh"}, "10.1.0.0/24"); err != nil || got != AdmitYes {
		t.Fatalf("named group: %v %v", got, err)
	}
	if got, err := c.SSHAdmittedFromRange(ctx, "lab-vpc", []string{"v2v-ssh"}, "10.9.0.0/24"); err != nil || got != AdmitNo {
		t.Fatalf("other range: %v %v", got, err)
	}
	if got, err := c.SSHAdmittedFromRange(ctx, "lab-vpc", nil, "10.1.0.0/24"); err != nil || got != AdmitUnknown {
		t.Fatalf("the default group: %v %v", got, err)
	}
}
