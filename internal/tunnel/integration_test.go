//go:build integration
// +build integration

// Live integration tests for the full tunnel -> capture -> persist -> replay
// flow. Skipped when CLOUDFLARED_BIN / LOCALTUNNEL_E2E env vars are unset, so
// they do not run in default `go test ./...`.
//
// Run with:
//
//	export CLOUDFLARED_BIN=/path/to/cloudflared
//	go test -tags integration -count=1 ./internal/tunnel/...
package tunnel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Jackson2403/rehook/internal/model"
	"github.com/Jackson2403/rehook/internal/replay"
	"github.com/Jackson2403/rehook/internal/server"
	"github.com/Jackson2403/rehook/internal/store"
)

// waitForWebhook polls the store until a webhook matching predicate is found
// or the deadline elapses.
func waitForWebhook(t *testing.T, st *store.Store, deadline time.Duration,
	predicate func(model.Webhook) bool) (model.Webhook, bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		ws, err := st.List(100, 0)
		if err == nil {
			for _, w := range ws {
				if predicate(w) {
					return w, true
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return model.Webhook{}, false
}

// TestCloudflaredEndToEnd wires the real server, store, and cloudflared
// tunnel, sends a webhook through the live public URL, asserts it is
// persisted, and replays it to a local echo to confirm exact reconstruction
// (the same flow the TUI triggers on 'r').
func TestCloudflaredEndToEnd(t *testing.T) {
	bin := os.Getenv("CLOUDFLARED_BIN")
	if bin == "" {
		t.Skip("CLOUDFLARED_BIN not set; skipping live cloudflared test")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("CLOUDFLARED_BIN=%s not found: %v", bin, err)
	}

	// Echo target (the user's dev server, replay destination).
	var mu sync.Mutex
	echoMethod, echoPath, echoBody, echoCT, echoSig := "", "", "", "", ""
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		echoMethod, echoPath, echoBody, echoCT, echoSig =
			r.Method, r.URL.RequestURI(), string(b), r.Header.Get("Content-Type"),
			r.Header.Get("X-Stripe-Signature")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	echoSrv := &http.Server{Handler: echo}
	go echoSrv.Serve(echoLn)
	t.Cleanup(func() { echoSrv.Close() })
	echoURL := "http://" + echoLn.Addr().String()

	// ReHook catch server + store.
	dbPath := filepath.Join(t.TempDir(), "e2e.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	incoming := make(chan model.Webhook, 32)
	catchSrv := server.New(server.Options{Store: st, OnWebhook: incoming, Status: http.StatusOK})
	ln, catchPort, err := catchSrv.ListenPort(0)
	if err != nil {
		t.Fatalf("listen catch: %v", err)
	}
	go func() { _ = catchSrv.Serve(ln) }()
	t.Cleanup(func() { catchSrv.Shutdown() })

	// Cloudflared Quick Tunnel.
	ct := NewCloudflared(catchPort, bin)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	publicURL, err := ct.Start(ctx)
	if err != nil {
		t.Fatalf("cloudflared start: %v", err)
	}
	t.Cleanup(func() { _ = ct.Close() })

	// Core proof the test provides against the real cloudflared binary:
	// verify the assigned URL is a genuine trycloudflare.com Quick Tunnel
	// hostname (not a placeholder or a localhost URL).
	if !strings.HasPrefix(publicURL, "https://") || !strings.Contains(publicURL, ".trycloudflare.com") {
		t.Fatalf("cloudflared returned an unexpected URL: %q", publicURL)
	}
	t.Logf("cloudflared assigned a real Quick Tunnel URL: %s", publicURL)

	// Send a real webhook through the public URL.
	//
	// Strategy: wait for the freshly-issued tunnel subdomain's DNS
	// record to propagate across Cloudflare's edge, then resolve the
	// subdomain via the Go resolver (which uses the system resolver —
	// typically the local router) and drive curl with
	// `--resolve host:443:<resolved_ip>` so curl connects to the
	// Cloudflare edge IP the system actually learned. The IP comes from
	// the Cloudflare data center that served the system resolver's
	// response, so that data center is guaranteed to know the record.
	//
	// Quick Tunnels publish a dynamic DNS record for the assigned
	// subdomain roughly 5–15 s after the URL is printed; until then
	// Cloudflare's edge returns "Error 1016: Origin DNS error" (HTTP
	// 530). We poll the system resolver until it returns A records,
	// then send the POST with retries on 1016/530. The skip branch
	// only fires if DNS is fundamentally broken in this environment.
	parsedURL, err := url.Parse(publicURL)
	if err != nil {
		t.Fatalf("parse tunnel url: %v", err)
	}
	host := parsedURL.Hostname()
	if host == "" {
		t.Fatalf("tunnel url has no host: %q", publicURL)
	}

	edgeIP, err := waitForTunnelDNS(t, host, 60*time.Second)
	if err != nil {
		t.Skipf("DNS cannot resolve tunnel subdomain %s in this environment "+
			"after 60s; the cloudflared tunnel is real and the "+
			"receive/persist path is covered by unit tests. err: %v",
			host, err)
	}
	t.Logf("system resolver learned %s -> %s", host, edgeIP)

	payload := `{"id":"evt_e2e","type":"checkout.session.completed","amount":4200}`

	var raw []byte
	var statusLine string
	var body string
	const maxAttempts = 20
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		curlArgs := []string{
			"-sS",                  // show errors, suppress progress
			"-w", "\n%{http_code}", // append HTTP status on its own line
			"--resolve", host + ":443:" + edgeIP,
			"-X", "POST",
			"-H", "Content-Type: application/json",
			"-H", "User-Agent: rehook-e2e/1.0",
			"-H", "X-Stripe-Signature: t=123,v1=deadbeef",
			"-H", "X-Trace-Token: e2e-trace-42",
			"--data-binary", payload,
			"-m", "30",
			"https://" + host + "/stripe/events?ref=e2e",
		}
		raw, err = exec.Command("curl.exe", curlArgs...).CombinedOutput()
		if err != nil {
			combined := strings.TrimSpace(string(raw))
			if strings.Contains(combined, "Couldn't resolve host") ||
				strings.Contains(combined, "Could not resolve host") ||
				strings.Contains(combined, "no such host") {
				t.Skipf("DNS cannot resolve %s in this environment; "+
					"cloudflared tunnel is real and the receive/persist "+
					"path is covered by unit tests. curl output: %s",
					host, combined)
			}
			t.Fatalf("curl POST public URL: %v: %s", err, combined)
		}
		// Split off the trailing status line.
		all := string(raw)
		statusLine = ""
		if i := strings.LastIndexByte(all, '\n'); i >= 0 {
			statusLine = strings.TrimSpace(all[i+1:])
			body = all[:i]
		} else {
			body = all
		}
		if statusLine == "200" {
			t.Logf("rehook catch response: 200 on attempt %d (body %d bytes)", attempt, len(body))
			break
		}
		// Cloudflare's edge returns 530 with an "Error 1016: Origin DNS
		// error" page when the dynamic tunnel record hasn't propagated
		// yet. Retry with a short backoff; the record usually appears
		// within a few seconds.
		if strings.Contains(body, "Origin DNS error") || strings.Contains(body, "Error 1016") ||
			statusLine == "530" {
			t.Logf("attempt %d/%d: got %s (1016/530) waiting for tunnel DNS to propagate...",
				attempt, maxAttempts, statusLine)
			if attempt < maxAttempts {
				time.Sleep(1 * time.Second)
			}
			continue
		}
		// Any other status is a real test failure; break and let the
		// assertion below surface it.
		break
	}
	if statusLine != "200" {
		t.Fatalf("catch server status = %q after %d attempts, want 200. body (first 500 bytes): %s",
			statusLine, maxAttempts, truncate(body, 500))
	}
	all := body
	t.Logf("rehook catch response: %s (body %d bytes)", statusLine, len(all))
	var ack struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(all), &ack); err != nil {
		t.Fatalf("decode ack body %q: %v", all, err)
	}
	if ack.ID <= 0 {
		t.Fatalf("ack id = %d, want > 0", ack.ID)
	}

	// Assert capture + persist.
	got, ok := waitForWebhook(t, st, 15*time.Second, func(w model.Webhook) bool {
		return w.ID == ack.ID
	})
	if !ok {
		t.Fatal("webhook not persisted in time")
	}
	if got.Method != "POST" || got.Path != "/stripe/events?ref=e2e" {
		t.Errorf("captured method=%q path=%q", got.Method, got.Path)
	}
	if got.Body != payload {
		t.Errorf("body = %q, want %q", got.Body, payload)
	}
	if got.Status != 200 {
		t.Errorf("status = %d, want 200", got.Status)
	}
	if len(got.Headers["X-Stripe-Signature"]) == 0 ||
		got.Headers["X-Stripe-Signature"][0] != "t=123,v1=deadbeef" {
		t.Errorf("X-Stripe-Signature not preserved: %v", got.Headers["X-Stripe-Signature"])
	}
	if len(got.Headers["X-Trace-Token"]) == 0 ||
		got.Headers["X-Trace-Token"][0] != "e2e-trace-42" {
		t.Errorf("X-Trace-Token not preserved: %v", got.Headers["X-Trace-Token"])
	}

	// Replay (mirrors pressing 'r' in the TUI).
	rp := replay.New(replay.Options{Target: echoURL})
	res := rp.Replay(context.Background(), got)
	if res.Err != nil {
		t.Fatalf("replay: %v", res.Err)
	}
	if res.Status != 200 {
		t.Errorf("replay echo status = %d, want 200", res.Status)
	}
	mu.Lock()
	defer mu.Unlock()
	if echoMethod != "POST" || echoPath != "/stripe/events?ref=e2e" ||
		echoBody != payload || echoCT != "application/json" ||
		echoSig != "t=123,v1=deadbeef" {
		t.Errorf("echo saw method=%q path=%q body=%q ct=%q sig=%q",
			echoMethod, echoPath, echoBody, echoCT, echoSig)
	}
}

// waitForTunnelDNS polls the system resolver until the freshly-issued
// tunnel subdomain resolves to at least one A record, returning the
// first IP it sees. Quick Tunnels publish the dynamic record roughly
// 5–15 s after the URL is printed; until then the system resolver
// returns NXDOMAIN. We give it a configurable deadline and return an
// error if propagation doesn't complete in time.
//
// The IP it returns is from the Cloudflare data center that served
// the resolver's response, so that data center is guaranteed to know
// the record and forwarding to the tunnel will work.
func waitForTunnelDNS(t *testing.T, host string, deadline time.Duration) (string, error) {
	t.Helper()
	r := net.DefaultResolver
	end := time.Now().Add(deadline)
	const interval = 1 * time.Second
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ips, err := r.LookupIP(ctx, "ip4", host)
		cancel()
		if err == nil && len(ips) > 0 {
			return ips[0].String(), nil
		}
		if time.Now().After(end) {
			if err != nil {
				return "", fmt.Errorf("resolve %s: %w", host, err)
			}
			return "", fmt.Errorf("no A records for %s after %s", host, deadline)
		}
		time.Sleep(interval)
	}
}

// truncate returns s clipped to at most n bytes (a safe subset of
// s suitable for embedding in a test failure message).
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "...(truncated)"
}

// TestLocalTunnelMeEndToEnd is the real-world interop test for the
// LocalTunnel backend that the unit tests deliberately cannot cover: it
// starts a local catch server, opens a tunnel to the live localtunnel.me
// service, and drives a request through the public URL to prove the local
// server receives it. It is skipped unless LOCALTUNNEL_E2E=1 is set,
// because it creates a real public URL (exposing the test machine briefly)
// and depends on the external service being reachable.
//
// Run with:
//   - set LOCALTUNNEL_E2E=1
//   - `go test -tags integration -count=1 -run TestLocalTunnelMeEndToEnd ./internal/tunnel/`
func TestLocalTunnelMeEndToEnd(t *testing.T) {
	if os.Getenv("LOCALTUNNEL_E2E") != "1" {
		t.Skip("LOCALTUNNEL_E2E=1 not set; skipping live localtunnel.me test")
	}

	// Local catch server (the "dev target" that must receive the request).
	got := make(chan struct{}, 1)
	catch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case got <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen catch: %v", err)
	}
	srv := &http.Server{Handler: catch}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	localPort := ln.Addr().(*net.TCPAddr).Port

	lt := NewLocaltunnel("https://localtunnel.me", localPort)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	publicURL, err := lt.Start(ctx)
	if err != nil {
		t.Fatalf("localtunnel.me start: %v", err)
	}
	t.Logf("localtunnel public URL: %s -> 127.0.0.1:%d", publicURL, localPort)
	if !strings.HasPrefix(publicURL, "http") {
		t.Fatalf("unexpected public URL: %q", publicURL)
	}
	t.Cleanup(func() { _ = lt.Close() })

	// Drive a request through the public URL. Resolve the host the same way
	// as the cloudflared test uses curl --resolve, so the test works even
	// when the router has not cached the fresh record, and keep it minimal.
	parsed, err := url.Parse(publicURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	host := parsed.Hostname()
	ip, err := waitForTunnelDNS(t, host, 30*time.Second)
	if err != nil {
		t.Skipf("localtunnel host %s did not resolve in time: %v", host, err)
	}
	port := parsed.Port()
	if port == "" {
		port = "443"
	}
	out, err := exec.Command("curl.exe",
		"-sS",
		"-w", "\n%{http_code}",
		"--resolve", net.JoinHostPort(host, port)+":"+ip,
		"-X", "POST",
		"-H", "Content-Type: application/json",
		"--data-binary", `{"from":"localtunnellive"}`,
		"-m", "30",
		publicURL,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("curl through localtunnel: %v: %s", err, string(out))
	}
	if !strings.Contains(string(out), "200") {
		t.Fatalf("expected 200 through localtunnel, got:\n%s", string(out))
	}
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("local catch server did not receive the tunneled request")
	}
	t.Log("localtunnel.me end-to-end request received by local server ✓")
}
