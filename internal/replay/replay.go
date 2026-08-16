// Package replay forwards captured webhooks to a local development server.
package replay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Jackson2403/rehook/internal/model"
)

// DefaultTarget is the local URL requests are replayed to unless overridden.
const DefaultTarget = "http://localhost:8080"

// Options configures a Replayer.
type Options struct {
	// Target is the base URL to forward requests to (e.g.
	// "http://localhost:8080").
	Target string
	// Timeout bounds the outgoing request.
	Timeout time.Duration
	// Log, when non-nil, receives human-readable results and errors.
	Log *log.Logger
}

// New builds a Replayer. Target may be empty to use DefaultTarget.
func New(opts Options) *Replayer {
	if opts.Target == "" {
		opts.Target = DefaultTarget
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 15 * time.Second
	}
	if opts.Log == nil {
		opts.Log = log.New(io.Discard, "", 0)
	}
	return &Replayer{
		target:  strings.TrimRight(opts.Target, "/"),
		timeout: opts.Timeout,
		log:     opts.Log,
		client:  &http.Client{Timeout: opts.Timeout},
	}
}

// Replayer forwards captured webhooks to the development target.
type Replayer struct {
	target  string
	timeout time.Duration
	log     *log.Logger
	client  *http.Client
}

// maxResponseBytes caps how much of the replay response body we retain, to
// avoid buffering unbounded responses from the dev target.
const maxResponseBytes = 256 << 10 // 256 KiB

// Result describes the outcome of a single replay.
type Result struct {
	WebhookID int64
	Method    string
	Path      string
	Status    int
	// Body is the captured response body from the dev target (bounded to
	// maxResponseBytes), available for inspection in the TUI.
	Body string
	// Duration is how long the replay round-trip took.
	Duration time.Duration
	Err      error
}

// hopByHopHeaders are per-hop HTTP headers that must not be forwarded when
// replaying a captured request to a local target. They describe the original
// client<->ReHook exchange, not the replay request, and some (like Connection)
// can corrupt the replay request if forwarded. RFC 7230 §6.1.
var hopByHopHeaders = map[string]bool{
	"connection":          true,
	"proxy-connection":    true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
}

// Replay reconstructs the captured request (method, path, body, and
// non-hop-by-hop headers) and forwards it to the target. It is a faithful
// reconstruction for replay purposes, but not a byte-for-byte copy of the
// original TCP exchange: connection/TLS/HTTP2 properties and hop-by-hop
// headers are not preserved, and request bodies above the capture limit are
// truncated.
func (r *Replayer) Replay(ctx context.Context, w model.Webhook) Result {
	res := Result{WebhookID: w.ID, Method: w.Method, Path: w.Path}

	req, err := http.NewRequestWithContext(ctx, w.Method, r.target+w.Path, bytes.NewReader([]byte(w.Body)))
	if err != nil {
		res.Err = fmt.Errorf("build replay request: %w", err)
		r.log.Printf("replay #%d: build request failed: %v", w.ID, err)
		return res
	}

	// Reconstruct headers, collapsing multi-valued headers. Hop-by-hop
	// headers are skipped (see hopByHopHeaders).
	for key, vals := range w.Headers {
		if hopByHopHeaders[strings.ToLower(key)] {
			continue
		}
		for _, v := range vals {
			req.Header.Add(key, v)
		}
	}

	start := time.Now()
	resp, err := r.client.Do(req)
	if err != nil {
		res.Err = fmt.Errorf("replay request: %w", err)
		r.log.Printf("replay #%d %s: %v", w.ID, w.Method, err)
		return res
	}
	defer resp.Body.Close()
	// Capture (a bounded prefix of) the response body so the TUI can
	// inspect what the dev target returned.
	bodyBytes, rErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if rErr != nil {
		res.Err = fmt.Errorf("read replay response: %w", rErr)
		r.log.Printf("replay #%d: read response: %v", w.ID, rErr)
		return res
	}
	if len(bodyBytes) > maxResponseBytes {
		bodyBytes = bodyBytes[:maxResponseBytes]
	}

	res.Duration = time.Since(start).Round(time.Millisecond)
	res.Status = resp.StatusCode
	res.Body = string(bodyBytes)
	r.log.Printf("replay #%d %s %s -> %d in %s", w.ID, w.Method, w.Path, resp.StatusCode, res.Duration)
	return res
}
