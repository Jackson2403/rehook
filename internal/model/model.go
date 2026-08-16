// Package model defines the core data types for ReHook.
package model

import (
	"net/http"
	"sort"
	"time"
)

// Webhook represents a single captured incoming request.
type Webhook struct {
	ID         int64
	Method     string
	Path       string
	Headers    map[string][]string
	Body       string
	Status     int
	ReceivedAt time.Time

	// Source is a best-effort human-readable origin of the request
	// (parsed from headers, e.g. a User-Agent or Referer). Optional.
	Source string
}

// NewWebhook builds a Webhook from an http request, the buffered body and
// the response status that was returned to the sender.
func NewWebhook(req *http.Request, body string, status int) Webhook {
	return Webhook{
		Method:     req.Method,
		Path:       req.URL.RequestURI(),
		Headers:    cloneHeaders(req.Header),
		Body:       body,
		Status:     status,
		ReceivedAt: time.Now(),
		Source:     deriveSource(req),
	}
}

// cloneHeaders returns a defensive copy of h.
func cloneHeaders(h http.Header) map[string][]string {
	if h == nil {
		return map[string][]string{}
	}
	out := make(map[string][]string, len(h))
	for k, v := range h {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// deriveSource returns a plausible request source string from headers.
func deriveSource(req *http.Request) string {
	for _, header := range []string{"Referer", "User-Agent", "Origin"} {
		if v := req.Header.Get(header); v != "" {
			return v
		}
	}
	return ""
}

// HeaderLines renders the (multi)map of headers in a stable, displayable
// "Key: value" line list, sorted by key.
func (w Webhook) HeaderLines() []string {
	keys := make([]string, 0, len(w.Headers))
	for k := range w.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var lines []string
	for _, k := range keys {
		for _, v := range w.Headers[k] {
			lines = append(lines, k+": "+v)
		}
	}
	return lines
}

// ShortPath returns the request path, truncated when very long so it fits
// compactly in a TUI list row.
func (w Webhook) ShortPath() string {
	if len(w.Path) <= 40 {
		return w.Path
	}
	return w.Path[:37] + "..."
}
