package vpc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"
)

// StopInstance asks for a stop action and waits until the server is stopped.
func TestStopInstanceAsksForAStopAndWaitsForStopped(t *testing.T) {
	var mu sync.Mutex
	var actions []map[string]any
	status, gets := "running", 0
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/instances/inst-1/actions", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		json.Unmarshal(b, &m)
		mu.Lock()
		actions = append(actions, m)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"id":"act-1","type":"stop","status":"pending"}`)
	})
	mux.HandleFunc("/v1/instances/inst-1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gets++
		if gets >= 2 {
			status = "stopped"
		}
		s := status
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "inst-1", "name": "n", "status": s})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := newSDKClientAt(srv.URL+"/v1", "eu-de", &core.NoAuthAuthenticator{})
	if err != nil {
		t.Fatal(err)
	}
	c.PollInterval = time.Millisecond
	if err := c.StopInstance(context.Background(), "inst-1", time.Second); err != nil {
		t.Fatal(err)
	}
	if len(actions) != 1 || actions[0]["type"] != "stop" {
		t.Fatalf("actions %v", actions)
	}
	if status != "stopped" {
		t.Fatalf("status %s", status)
	}
}
