package store

import (
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Jackson2403/rehook/internal/model"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func sampleWebhook(t *testing.T, path string) model.Webhook {
	t.Helper()
	req := httptest.NewRequest("POST", path, nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test", "abc")
	w := model.NewWebhook(req, `{"key":"value"}`, 200)
	return w
}

func TestInsertAndGet(t *testing.T) {
	s := newTestStore(t)
	in := sampleWebhook(t, "/test/hook")

	id, err := s.Insert(in)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if id <= 0 {
		t.Fatalf("insert returned id %d, want > 0", id)
	}

	got, err := s.Get(id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Method != "POST" || got.Path != "/test/hook" {
		t.Errorf("got method=%q path=%q, want POST /test/hook", got.Method, got.Path)
	}
	if got.Body != `{"key":"value"}` {
		t.Errorf("body = %q", got.Body)
	}
	if got.Headers["X-Test"][0] != "abc" {
		t.Errorf("x-test header not preserved: %v", got.Headers["X-Test"])
	}
	if got.ReceivedAt.IsZero() {
		t.Error("expected received_at to be parsed")
	}
	if got.ID != id {
		t.Errorf("id = %d, want %d", got.ID, id)
	}
}

func TestInsertMissingReturnsNoRows(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Get(99999); err == nil {
		t.Error("expected error for missing webhook")
	}
}

func TestListOrderAndLimit(t *testing.T) {
	s := newTestStore(t)
	for i := 0; i < 5; i++ {
		if _, err := s.Insert(sampleWebhook(t, "/hook")); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}

	ws, err := s.List(3, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(ws) != 3 {
		t.Fatalf("len = %d, want 3", len(ws))
	}
	// Newest first: ids should be descending.
	for i := 1; i < len(ws); i++ {
		if ws[i].ID > ws[i-1].ID {
			t.Errorf("list not newest-first: %d after %d", ws[i].ID, ws[i-1].ID)
		}
	}
}

func TestCount(t *testing.T) {
	s := newTestStore(t)
	for i := 0; i < 3; i++ {
		if _, err := s.Insert(sampleWebhook(t, "/hook")); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	n, err := s.Count()
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 3 {
		t.Errorf("count = %d, want 3", n)
	}
}
