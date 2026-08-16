package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Jackson2403/rehook/internal/model"
	"github.com/Jackson2403/rehook/internal/store"
)

func setup(t *testing.T) (*Server, *store.Store, chan model.Webhook) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	out := make(chan model.Webhook, 16)
	srv := New(Options{Store: st, OnWebhook: out, Status: http.StatusOK})
	return srv, st, out
}

func send(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "rehook-test")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestCapturePersistsAndForwards(t *testing.T) {
	srv, st, out := setup(t)
	rr := send(t, srv.Handler(), "POST", "/stripe/webhook", `{"id":"evt_1"}`)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}

	// Should be on the channel.
	select {
	case w := <-out:
		if w.Method != "POST" || w.Path != "/stripe/webhook" {
			t.Errorf("forwarded method=%q path=%q", w.Method, w.Path)
		}
		if w.Body != `{"id":"evt_1"}` {
			t.Errorf("forwarded body = %q", w.Body)
		}
	default:
		t.Fatal("expected webhook on outgoing channel")
	}

	// Should be persisted.
	n, err := st.Count()
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Errorf("persisted count = %d, want 1", n)
	}

	list, err := st.List(10, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].Headers["Content-Type"][0] != "application/json" {
		t.Errorf("unexpected stored webhook: %+v", list)
	}
}

func TestCaptureNonBlockingChannelFull(t *testing.T) {
	srv, st, _ := setup(t)
	full := make(chan model.Webhook, 1)
	full <- model.Webhook{}
	srv.Outgoing = full // buffer already full -> send must not block

	// Request should still complete successfully even though the channel is
	// full (no blocking, no deadlock).
	rr := send(t, srv.Handler(), "GET", "/x", "hi")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 even with full channel", rr.Code)
	}
	n, _ := st.Count()
	if n != 1 {
		t.Errorf("persisted count = %d, want 1", n)
	}
}

func TestStatusOverride(t *testing.T) {
	srv, st, _ := setup(t)
	srv.Status = http.StatusAccepted
	rr := send(t, srv.Handler(), "POST", "/", "x")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rr.Code)
	}
	list, _ := st.List(1, 0)
	if list[0].Status != http.StatusAccepted {
		t.Errorf("stored status = %d, want 202", list[0].Status)
	}
}

// TestConcurrentIngestion verifies that many concurrent webhook requests are
// all persisted to the store (SQLite writes must not be lost or collide under
// load). The live TUI channel may drop notifications, but persistence must be
// complete.
func TestConcurrentIngestion(t *testing.T) {
	srv, st, _ := setup(t)
	const n = 50

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			body := fmt.Sprintf(`{"n":%d}`, i)
			req := httptest.NewRequest("POST", "/hook", strings.NewReader(body))
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, req)
		}(i)
	}
	close(start)
	wg.Wait()

	count, err := st.Count()
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != n {
		t.Fatalf("persisted count = %d, want %d (all requests must be stored)", count, n)
	}
}

// TestBodyTruncation verifies that a request body larger than the capture
// limit is truncated before persistence, with an explicit limit that is much
// smaller than production so the test stays fast.
func TestBodyTruncation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	const limit = 1024
	srv := New(Options{Store: st, Status: http.StatusOK, BodyLimit: limit})

	big := strings.Repeat("x", limit*3)
	req := httptest.NewRequest("POST", "/hook", strings.NewReader(big))
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}

	list, err := st.List(10, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("persisted rows = %d, want 1", len(list))
	}
	if got := len(list[0].Body); got != limit {
		t.Errorf("stored body length = %d, want %d (truncated at limit)", got, limit)
	}
	// The stored body must be the first `limit` bytes of the original.
	if list[0].Body != big[:limit] {
		t.Error("stored body does not match the truncated prefix of the request")
	}
}
