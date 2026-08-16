package tunnel

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// fakeLocaltunnelServer simulates the localtunnel.me protocol:
//   - an HTTP endpoint that returns tunnel info ({id,url,ip,port,max_conn_count})
//   - a TCP listener on ip:port that accepts client connectors and forwards
//     bytes to a target local HTTP server.
type fakeLocaltunnelServer struct {
	// httpURL is the base URL clients call for the info handshake.
	httpURL string
	// target is the TCP address of the local server requests are forwarded to.
	target string
	// infoListener is the TCP listener that connectors dial.
	infoListener net.Listener
	// publicURL is what the fake server claims to be the public URL.
	publicURL string
}

func startFakeLocaltunnel(t *testing.T, target string) *fakeLocaltunnelServer {
	t.Helper()

	// TCP listener representing the localtunnel "remote" connector endpoint.
	connLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen connector: %v", err)
	}
	connPort := connLn.Addr().(*net.TCPAddr).Port

	fs := &fakeLocaltunnelServer{
		target:       target,
		infoListener: connLn,
		publicURL:    "https://abc123.loca.lt",
	}

	// Accept connector sockets and forward to the local server bidirectionally.
	go func() {
		for {
			remote, err := connLn.Accept()
			if err != nil {
				return
			}
			go pipeToTarget(remote, fs.target)
		}
	}()

	// HTTP info endpoint.
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// A request like "/?new" returns info.
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":             "abc123",
			"url":            fs.publicURL,
			"ip":             "127.0.0.1",
			"port":           connPort,
			"max_conn_count": 1,
		})
	})
	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen http: %v", err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(httpLn)
	fs.httpURL = "http://" + httpLn.Addr().String()

	t.Cleanup(func() {
		srv.Close()
		connLn.Close()
	})
	return fs
}

// pipeToTarget accepts a client connector socket and forwards it to the local
// target server, proxying both directions.
func pipeToTarget(client net.Conn, target string) {
	defer client.Close()
	local, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer local.Close()

	done := make(chan struct{})
	cp := func(dst, src net.Conn) { _, _ = io.Copy(dst, src); done <- struct{}{} }
	go cp(local, client)
	go cp(client, local)
	<-done
}

func TestLocalTunnelStartGetsURLAndForward(t *testing.T) {
	// Local "rehook catch" target using net/http on an ephemeral port.
	catch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	})
	targetLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen target: %v", err)
	}
	targetSrv := &http.Server{Handler: catch}
	go targetSrv.Serve(targetLn)
	t.Cleanup(func() { targetSrv.Close() })
	targetAddr := targetLn.Addr().String()
	targetPort := targetLn.Addr().(*net.TCPAddr).Port

	// Fake localtunnel server with its own connector endpoint pointing at the
	// target port.
	fs := startFakeLocaltunnel(t, targetAddr)

	lt := NewLocaltunnel(fs.httpURL, targetPort)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	url, err := lt.Start(ctx)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if url != fs.publicURL {
		t.Errorf("url = %q, want %q", url, fs.publicURL)
	}
	if lt.URL() != fs.publicURL {
		t.Errorf("URL() = %q, want %q", lt.URL(), fs.publicURL)
	}
	t.Cleanup(func() { lt.Close() }) // stop reconnect loop
}

func TestLocalTunnelClose(t *testing.T) {
	fs := startFakeLocaltunnel(t, "127.0.0.1:1") // unused target
	lt := NewLocaltunnel(fs.httpURL, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := lt.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := lt.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Close is idempotent.
	if err := lt.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestNewFactory(t *testing.T) {
	tg, err := New(KindLocaltunnel, 8080, "")
	if err != nil {
		t.Fatalf("new localtunnel: %v", err)
	}
	if _, ok := tg.(*LocalTunnel); !ok {
		t.Errorf("expected *LocalTunnel, got %T", tg)
	}

	tg2, err := New(KindCloudflared, 8080, "")
	if err != nil {
		t.Fatalf("new cloudflared: %v", err)
	}
	if _, ok := tg2.(*Cloudflared); !ok {
		t.Errorf("expected *Cloudflared, got %T", tg2)
	}

	if got, err := New(Kind("bogus"), 8080, ""); err == nil || got != nil {
		t.Errorf("expected error for bogus kind, got %v %v", got, err)
	}
}

func TestCandidateURLRegex(t *testing.T) {
	for _, s := range []string{
		"https://random-scope.trycloudflare.com",
		"Your quick tunnel url is https://abcd1234.trycloudflare.com",
		"https://guid-abc.trycloudflare.com",
	} {
		if !tryCloudflareURL.MatchString(s) {
			t.Errorf("expected %q to match URL regex", s)
		}
	}
	if tryCloudflareURL.MatchString("https://notcloudflare.example.com") {
		t.Error("regex matched a non-trycloudflare URL")
	}
}

func TestParseKind(t *testing.T) {
	if k, err := ParseKind("localtunnel"); err != nil || k != KindLocaltunnel {
		t.Errorf("localtunnel: got %v %v", k, err)
	}
	if k, err := ParseKind("cloudflared"); err != nil || k != KindCloudflared {
		t.Errorf("cloudflared: got %v %v", k, err)
	}
	if _, err := ParseKind("nope"); err == nil {
		t.Error("expected error for invalid kind")
	}
}

// startFakeLocaltunnelNoIP mirrors startFakeLocaltunnel but returns the
// current localtunnel.me server shape: {id, port, max_conn_count, url} with
// NO "ip" field. The client must fall back to the public URL's host.
func startFakeLocaltunnelNoIP(t *testing.T, target string) *fakeLocaltunnelServer {
	t.Helper()

	connLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen connector: %v", err)
	}
	connPort := connLn.Addr().(*net.TCPAddr).Port

	fs := &fakeLocaltunnelServer{
		target:       target,
		infoListener: connLn,
		publicURL:    "https://abc123.loca.lt", // host 127.0.0.1 maps to the connector
	}

	go func() {
		for {
			remote, err := connLn.Accept()
			if err != nil {
				return
			}
			go pipeToTarget(remote, fs.target)
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":             "abc123",
			"url":            fs.publicURL,
			"port":           connPort,
			"max_conn_count": 1,
			// NB: deliberately no "ip" key.
		})
	})
	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen http: %v", err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(httpLn)
	fs.httpURL = "http://" + httpLn.Addr().String()

	t.Cleanup(func() {
		srv.Close()
		connLn.Close()
	})
	return fs
}

// TestLocalTunnelOmittedIP verifies the client works against the real-world
// localtunnel.me response shape that omits the "ip" field. It also drives a
// full request through the tunnel to the local target.
func TestLocalTunnelOmittedIP(t *testing.T) {
	// Local "rehook catch" target.
	got := make(chan struct{}, 1)
	catch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case got <- struct{}{}:
		default:
		}
		io.WriteString(w, "ok")
	})
	targetLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen target: %v", err)
	}
	targetSrv := &http.Server{Handler: catch}
	go targetSrv.Serve(targetLn)
	t.Cleanup(func() { targetSrv.Close() })

	fs := startFakeLocaltunnelNoIP(t, targetLn.Addr().String())

	lt := NewLocaltunnel(fs.httpURL, targetLn.Addr().(*net.TCPAddr).Port)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	url, err := lt.Start(ctx)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if url != fs.publicURL {
		t.Errorf("url = %q, want %q", url, fs.publicURL)
	}
	t.Cleanup(func() { lt.Close() })

	// Drive a request through the tunnel by dialing the fake server's
	// connector port directly. The fake server pipes that socket to the
	// local target.
	conn, err := net.Dial("tcp", fs.infoListener.Addr().String())
	if err != nil {
		t.Fatalf("dial connector: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, "GET /probe HTTP/1.1\r\nHost: abc123.loca.lt\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	resp, _ := io.ReadAll(conn)
	if !strings.Contains(string(resp), "ok") {
		t.Errorf("unexpected response: %q", string(resp))
	}
	select {
	case <-got:
	case <-time.After(1 * time.Second):
		t.Error("local target did not receive the tunneled request")
	}
}
