package objectstore

import (
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

const (
	apiKey     = "cos-api-key-marker"
	tokenValue = "iam-access-token-marker"
	instance   = "11111111-2222-3333-4444-555555555555"
)

type seen struct{ Method, Path, Query, Auth, Instance, Range string }

type fakeCOS struct {
	mu      sync.Mutex
	reqs    []seen
	objects map[string][]byte // "bucket/key"
	buckets map[string]bool
	tokens  int
	fail    map[string]int // "METHOD /path" to a status
}

func (f *fakeCOS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/identity/token" {
		f.tokens++
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "urn:ibm:params:oauth:grant-type:apikey" || r.Form.Get("apikey") != apiKey {
			http.Error(w, "bad key "+r.Form.Get("apikey"), http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"` + tokenValue + `","expires_in":3600}`))
		return
	}
	f.reqs = append(f.reqs, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("ibm-service-instance-id"), r.Header.Get("Range")})
	if r.Header.Get("Authorization") != "Bearer "+tokenValue {
		http.Error(w, "no", http.StatusForbidden)
		return
	}
	if code := f.fail[r.Method+" "+r.URL.Path]; code != 0 {
		http.Error(w, "<Error><Code>Broken</Code><Message>key "+apiKey+" "+tokenValue+"</Message></Error>", code)
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	bucket, key := parts[0], ""
	if len(parts) == 2 {
		key = parts[1]
	}
	switch {
	case key == "" && r.Method == http.MethodPut:
		if r.Header.Get("ibm-service-instance-id") != instance {
			http.Error(w, "no instance", http.StatusForbidden)
			return
		}
		if f.buckets[bucket] {
			http.Error(w, "<Error><Code>BucketAlreadyOwnedByYou</Code></Error>", http.StatusConflict)
			return
		}
		f.buckets[bucket] = true
	case key == "" && r.Method == http.MethodGet:
		var b strings.Builder
		b.WriteString(`<ListBucketResult><IsTruncated>false</IsTruncated>`)
		for k, v := range f.objects {
			if strings.HasPrefix(k, bucket+"/") && strings.HasPrefix(strings.TrimPrefix(k, bucket+"/"), r.URL.Query().Get("prefix")) {
				fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>%d</Size></Contents>`, strings.TrimPrefix(k, bucket+"/"), len(v))
			}
		}
		b.WriteString(`</ListBucketResult>`)
		_, _ = w.Write([]byte(b.String()))
	case key == "" && r.Method == http.MethodDelete:
		for k := range f.objects {
			if strings.HasPrefix(k, bucket+"/") {
				http.Error(w, "<Error><Code>BucketNotEmpty</Code></Error>", http.StatusConflict)
				return
			}
		}
		if !f.buckets[bucket] {
			http.Error(w, "<Error><Code>NoSuchBucket</Code></Error>", http.StatusNotFound)
			return
		}
		delete(f.buckets, bucket)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet:
		body, ok := f.objects[bucket+"/"+key]
		if !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
			return
		}
		if rg := r.Header.Get("Range"); rg == "bytes=-512" {
			if len(body) > 512 {
				body = body[len(body)-512:]
			}
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(body)
	case r.Method == http.MethodDelete:
		if _, ok := f.objects[bucket+"/"+key]; !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
			return
		}
		delete(f.objects, bucket+"/"+key)
		w.WriteHeader(http.StatusNoContent)
	}
}

func newStore(t *testing.T, f *fakeCOS) *Client {
	t.Helper()
	if f.objects == nil {
		f.objects = map[string][]byte{}
	}
	if f.buckets == nil {
		f.buckets = map[string]bool{}
	}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	c, err := New(Config{Region: "eu-de", InstanceID: instance, APIKey: apiKey, Endpoint: srv.URL, IAMURL: srv.URL, CAPEM: string(pemBytes)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// vhd makes the bytes of a dynamic VHD that is current bytes large: 1 KiB of other data, then the 512 byte footer.
func vhd(current uint64) []byte {
	b := make([]byte, 1024+512)
	copy(b[1024:], "conectix")
	binary.BigEndian.PutUint64(b[1024+40:], current-1_000_000) // the size the geometry gives is a little short
	binary.BigEndian.PutUint64(b[1024+48:], current)
	return b
}

func TestACreatedBucketIsMadeInTheInstanceWithATokenFromTheKey(t *testing.T) {
	f := &fakeCOS{}
	c := newStore(t, f)
	if err := c.CreateBucket(t.Context(), "v2v-move-1"); err != nil {
		t.Fatal(err)
	}
	if !f.buckets["v2v-move-1"] || f.reqs[0].Instance != instance || f.reqs[0].Auth != "Bearer "+tokenValue {
		t.Fatalf("%+v", f.reqs)
	}
	// a second create of the move's own bucket is not an error: a resumed or repeated step must be safe
	if err := c.CreateBucket(t.Context(), "v2v-move-1"); err != nil {
		t.Fatalf("%v", err)
	}
}

func TestTheTokenIsReusedUntilItIsNearlyOutOfDate(t *testing.T) {
	f := &fakeCOS{}
	c := newStore(t, f)
	for i := 0; i < 3; i++ {
		if _, err := c.List(t.Context(), "bkt", "x"); err != nil {
			t.Fatal(err)
		}
	}
	if f.tokens != 1 {
		t.Fatalf("%d tokens were asked for", f.tokens)
	}
}

func TestListReturnsTheKeysWithTheirSizes(t *testing.T) {
	f := &fakeCOS{objects: map[string][]byte{"bkt/a-0.vhd": make([]byte, 10), "bkt/a-1.vhd": make([]byte, 20), "bkt/other": make([]byte, 5)}}
	c := newStore(t, f)
	got, err := c.List(t.Context(), "bkt", "a-")
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	sizes := map[string]int64{}
	for _, o := range got {
		sizes[o.Key] = o.Size
	}
	if sizes["a-0.vhd"] != 10 || sizes["a-1.vhd"] != 20 {
		t.Fatalf("%v", sizes)
	}
}

func TestDiskSizeReadsTheCurrentSizeFromTheVHDFooterWithARangedRead(t *testing.T) {
	f := &fakeCOS{objects: map[string][]byte{"bkt/a-0.vhd": vhd(107_374_182_400)}}
	n, err := newStore(t, f).DiskSize(t.Context(), "bkt", "a-0.vhd")
	if err != nil || n != 107_374_182_400 {
		t.Fatalf("%d %v", n, err)
	}
	if last := f.reqs[len(f.reqs)-1]; last.Range != "bytes=-512" {
		t.Fatalf("the read was not ranged: %+v", last)
	}
}

func TestDiskSizeRefusesAnObjectThatIsNotAVHD(t *testing.T) {
	f := &fakeCOS{objects: map[string][]byte{"bkt/a-0.vhd": make([]byte, 2048)}}
	if _, err := newStore(t, f).DiskSize(t.Context(), "bkt", "a-0.vhd"); help.CodeOf(err) != "classic-export-not-vhd" {
		t.Fatalf("%v", err)
	}
}

func TestDeletesOfAnObjectAndABucketThatAreGoneAreNotErrors(t *testing.T) {
	f := &fakeCOS{objects: map[string][]byte{"bkt/a": {1}}, buckets: map[string]bool{"bkt": true}}
	c := newStore(t, f)
	if err := c.DeleteBucket(t.Context(), "bkt"); err == nil {
		t.Fatal("a bucket that holds an object was deleted")
	}
	for i := 0; i < 2; i++ {
		if err := c.DeleteObject(t.Context(), "bkt", "a"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := c.DeleteBucket(t.Context(), "bkt"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNoErrorShowsTheKeyOrTheToken(t *testing.T) {
	f := &fakeCOS{fail: map[string]int{"GET /bkt": 500}}
	c := newStore(t, f)
	_, err := c.List(t.Context(), "bkt", "")
	if err == nil || strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), tokenValue) {
		t.Fatalf("%v", err)
	}
}

func TestTheWorkerAddressIsTheDirectEndpointAndTheExportAddressNamesRegionBucketAndObject(t *testing.T) {
	if got := DirectHost("eu-de"); got != "s3.direct.eu-de.cloud-object-storage.appdomain.cloud" {
		t.Error(got)
	}
	if got := ExportURI("eu-de", "bkt", "p/x.vhd"); got != "cos://eu-de/bkt/p/x.vhd" {
		t.Error(got)
	}
}

func TestAnUnsafeBucketOrKeyIsRefusedBeforeAnyRequest(t *testing.T) {
	f := &fakeCOS{}
	c := newStore(t, f)
	if err := c.CreateBucket(t.Context(), "Bad Name"); err == nil {
		t.Error("bucket accepted")
	}
	if err := c.DeleteObject(t.Context(), "bkt", "../x"); err == nil {
		t.Error("key accepted")
	}
	if len(f.reqs) != 0 || f.tokens != 0 {
		t.Fatal("a request was made")
	}
}

func TestListOfABucketThatDoesNotExistIsEmptyAndRegionIsTheConfiguredOne(t *testing.T) {
	c := newStore(t, &fakeCOS{fail: map[string]int{"GET /gone": 404}})
	got, err := c.List(t.Context(), "gone", "x")
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if c.Region() != "eu-de" {
		t.Error(c.Region())
	}
}
