package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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
