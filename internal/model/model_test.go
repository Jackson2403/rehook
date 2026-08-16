package model

import (
	"net/http/httptest"
	"testing"
)

func TestNewWebhook(t *testing.T) {
	req := httptest.NewRequest("POST", "/stripe/webhook", nil)
	req.Host = "example.ngrok.io"
	req.Header.Set("User-Agent", "curl/8.0")
	req.Header.Set("X-Stripe-Signature", "sig123")

	w := NewWebhook(req, `{"type":"checkout"}`, 200)

	if w.Method != "POST" {
		t.Errorf("method = %q, want %q", w.Method, "POST")
	}
	if w.Path != "/stripe/webhook" {
		t.Errorf("path = %q, want %q", w.Path, "/stripe/webhook")
	}
	if w.Status != 200 {
		t.Errorf("status = %d, want 200", w.Status)
	}
	if w.Body != `{"type":"checkout"}` {
		t.Errorf("body = %q", w.Body)
	}
	if w.Source != "curl/8.0" {
		t.Errorf("source = %q, want user-agent", w.Source)
	}
	if len(w.Headers) == 0 {
		t.Error("expected headers to be populated")
	}
}

func TestHeaderLinesSorted(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Zebra", "1")
	req.Header.Set("Alpha", "2")
	w := NewWebhook(req, "", 200)

	lines := w.HeaderLines()
	// Sorted by key: Alpha before Zebra.
	if lines[0] != "Alpha: 2" {
		t.Errorf("first line = %q, want Alpha first", lines[0])
	}
	if lines[len(lines)-1] != "Zebra: 1" {
		t.Errorf("last line = %q, want Zebra last", lines[len(lines)-1])
	}
}

func TestNewWebhookNilHeaders(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	w := NewWebhook(req, "", 200)
	if w.Headers == nil {
		t.Error("expected non-nil Headers map even with empty request")
	}
}
