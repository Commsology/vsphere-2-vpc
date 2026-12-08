package vpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/IBM/go-sdk-core/v5/core"
)

// rulesServer is a VPC that keeps the rules of two security groups, and records what was made and deleted.
type rulesServer struct {
	mu      sync.Mutex
	rules   map[string][]map[string]any
	created []map[string]any
	deleted []string
}

func portRulesAPI(t *testing.T, rs *rulesServer) *SDKClient {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/v1/vpcs", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"vpcs": []map[string]any{{"id": "vpc-1", "name": "lab-vpc", "default_security_group": map[string]any{"id": "sg-default", "name": "default"}}}})
	})
	mux.HandleFunc("/v1/vpcs/vpc-1", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"id": "vpc-1", "name": "lab-vpc", "default_security_group": map[string]any{"id": "sg-default", "name": "default"}})
	})
	mux.HandleFunc("/v1/security_groups", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"security_groups": []map[string]any{{"id": "sg-default", "name": "default"}, {"id": "sg-worker", "name": "v2v-worker"}}})
	})
	for _, id := range []string{"sg-default", "sg-worker"} {
		id := id
		mux.HandleFunc("/v1/security_groups/"+id+"/rules", func(w http.ResponseWriter, r *http.Request) {
			rs.mu.Lock()
			defer rs.mu.Unlock()
			if r.Method == http.MethodPost {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				rs.created = append(rs.created, map[string]any{"group": id, "body": body})
				rule := map[string]any{"id": "rule-new", "direction": body["direction"], "protocol": body["protocol"], "port_min": body["port_min"], "port_max": body["port_max"], "ip_version": "ipv4", "remote": body["remote"]}
				rs.rules[id] = append(rs.rules[id], rule)
				reply(w, 201, rule)
				return
			}
			reply(w, 200, map[string]any{"rules": rs.rules[id]})
		})
		mux.HandleFunc("/v1/security_groups/"+id+"/rules/", func(w http.ResponseWriter, r *http.Request) {
			rs.mu.Lock()
			defer rs.mu.Unlock()
			ruleID := r.URL.Path[len("/v1/security_groups/"+id+"/rules/"):]
			for i, rule := range rs.rules[id] {
				if rule["id"] == ruleID {
					rs.rules[id] = append(rs.rules[id][:i], rs.rules[id][i+1:]...)
					rs.deleted = append(rs.deleted, id+"/"+ruleID)
					w.WriteHeader(204)
					return
				}
			}
			reply(w, 404, map[string]any{"errors": []map[string]any{{"code": "not_found", "message": "gone"}}})
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOpenPortAddsOneInboundTCPRuleFromTheSourceAddressOnlyInTheFirstGroup(t *testing.T) {
	rs := &rulesServer{rules: map[string][]map[string]any{}}
	c := portRulesAPI(t, rs)
	got, err := c.OpenPort(context.Background(), "lab-vpc", []string{"v2v-worker", "default"}, 9443, "10.118.0.10")
	if err != nil || got.GroupID != "sg-worker" || got.RuleID != "rule-new" || !got.Created {
		t.Fatalf("%+v %v", got, err)
	}
	if len(rs.created) != 1 {
		t.Fatalf("created %v", rs.created)
	}
	body := rs.created[0]["body"].(map[string]any)
	remote, _ := body["remote"].(map[string]any)
	if rs.created[0]["group"] != "sg-worker" || body["direction"] != "inbound" || body["protocol"] != "tcp" || body["port_min"] != float64(9443) || body["port_max"] != float64(9443) || remote["address"] != "10.118.0.10" {
		t.Fatalf("rule %v", body)
	}
}

func TestOpenPortWithNoGroupUsesTheVPCsDefaultGroup(t *testing.T) {
	rs := &rulesServer{rules: map[string][]map[string]any{}}
	got, err := portRulesAPI(t, rs).OpenPort(context.Background(), "lab-vpc", nil, 9443, "10.118.0.10")
	if err != nil || got.GroupID != "sg-default" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestOpenPortLeavesAnIdenticalRuleThatWasThereBeforeAndSaysItDidNotMakeIt(t *testing.T) {
	rs := &rulesServer{rules: map[string][]map[string]any{"sg-worker": {{"id": "rule-old", "direction": "inbound", "protocol": "tcp", "port_min": 9443, "port_max": 9443, "ip_version": "ipv4", "remote": map[string]any{"address": "10.118.0.10"}}}}}
	got, err := portRulesAPI(t, rs).OpenPort(context.Background(), "lab-vpc", []string{"v2v-worker"}, 9443, "10.118.0.10")
	if err != nil || got.RuleID != "rule-old" || got.Created || len(rs.created) != 0 {
		t.Fatalf("%+v %v created %v", got, err, rs.created)
	}
}

func TestOpenPortRefusesAnAddressThatIsNotOneAddress(t *testing.T) {
	rs := &rulesServer{rules: map[string][]map[string]any{}}
	for _, from := range []string{"", "10.0.0.0/8", "any"} {
		if _, err := portRulesAPI(t, rs).OpenPort(context.Background(), "lab-vpc", nil, 9443, from); err == nil {
			t.Fatalf("%q was accepted", from)
		}
	}
	if len(rs.created) != 0 {
		t.Fatalf("created %v", rs.created)
	}
}

func TestClosePortDeletesTheRuleAndAGoneRuleIsNotAnError(t *testing.T) {
	rs := &rulesServer{rules: map[string][]map[string]any{}}
	c := portRulesAPI(t, rs)
	got, err := c.OpenPort(context.Background(), "lab-vpc", []string{"v2v-worker"}, 9443, "10.118.0.10")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ClosePort(context.Background(), got); err != nil || len(rs.deleted) != 1 || rs.deleted[0] != "sg-worker/rule-new" {
		t.Fatalf("%v deleted %v", err, rs.deleted)
	}
	if err := c.ClosePort(context.Background(), got); err != nil {
		t.Fatalf("a rule that is gone: %v", err)
	}
}
