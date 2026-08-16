package replay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Jackson2403/rehook/internal/model"
)

func TestReplayReconstructsRequest(t *testing.T) {
	var mu sync.Mutex
	var gotMethod, gotPath, gotBody, gotCT, gotCustom string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotMethod = r.Method
		gotPath = r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		gotCT = r.Header.Get("Content-Type")
		gotCustom = r.Header.Get("X-Replay-Test")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		io.WriteString(w, `{"ok":true,"echoed":1}`)
	}))
	defer ts.Close()

	wh := model.Webhook{
		ID:     42,
		Method: "POST",
		Path:   "/stripe/events?debug=1",
		Body:   `{"id":"evt_9"}`,
		Headers: map[string][]string{
			"Content-Type":   {"application/json"},
			"X-Replay-Test":  {"magic"},
			"X-Multi-Header": {"a", "b"},
		},
		Status: 200,
	}

	rp := New(Options{Target: ts.URL, Timeout: 5 * time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res := rp.Replay(ctx, wh)
	if res.Err != nil {
		t.Fatalf("replay: %v", res.Err)
	}
	if res.Status != 201 {
		t.Errorf("status = %d, want 201", res.Status)
	}
	if res.Body != `{"ok":true,"echoed":1}` {
		t.Errorf("body = %q, want %q", res.Body, `{"ok":true,"echoed":1}`)
	}
	// Duration is not asserted to be > 0 — a loopback replay can round to 0ms
	// and that is not a guarantee of the replay engine.
	_ = res.Duration

	mu.Lock()
	defer mu.Unlock()
	if gotMethod != "POST" {
		t.Errorf("method = %q", gotMethod)
	}
	if gotPath != "/stripe/events?debug=1" {
		t.Errorf("path = %q", gotPath)
	}
	if gotBody != `{"id":"evt_9"}` {
		t.Errorf("body = %q", gotBody)
	}
	if gotCT != "application/json" {
		t.Errorf("content-type = %q", gotCT)
	}
	if gotCustom != "magic" {
		t.Errorf("x-replay-test = %q", gotCustom)
	}
}

func TestReplayBadRequestReturnsError(t *testing.T) {
	rp := New(Options{Target: "http://127.0.0.1:1", Timeout: time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	res := rp.Replay(ctx, model.Webhook{ID: 1, Method: "GET", Path: "/"})
	if res.Err == nil {
		t.Fatal("expected error for unreachable target")
	}
}

func TestReplayDefaultTarget(t *testing.T) {
	rp := New(Options{})
	if rp.target != DefaultTarget {
		t.Errorf("default target = %q, want %q", rp.target, DefaultTarget)
	}
}

func TestReplayStripsHopByHopHeaders(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got["connection"] = r.Header.Get("Connection")
		got["transfer-encoding"] = r.Header.Get("Transfer-Encoding")
		got["keep-alive"] = r.Header.Get("Keep-Alive")
		got["x-real"] = r.Header.Get("X-Real")
		w.WriteHeader(200)
	}))
	defer ts.Close()

	wh := model.Webhook{
		ID:     7,
		Method: "POST",
		Path:   "/",
		Body:   "x",
		Headers: map[string][]string{
			"Connection":        {"close"},
			"Keep-Alive":        {"timeout=5"},
			"Transfer-Encoding": {"chunked"},
			"X-Real":            {"yes"},
		},
	}
	rp := New(Options{Target: ts.URL, Timeout: 5 * time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if res := rp.Replay(ctx, wh); res.Err != nil {
		t.Fatalf("replay: %v", res.Err)
	}

	mu.Lock()
	defer mu.Unlock()
	if got["x-real"] != "yes" {
		t.Errorf("X-Real not forwarded: %q", got["x-real"])
	}
	for _, h := range []string{"connection", "transfer-encoding", "keep-alive"} {
		if got[h] != "" {
			t.Errorf("hop-by-hop header %q was forwarded (got %q), want stripped", h, got[h])
		}
	}
}
