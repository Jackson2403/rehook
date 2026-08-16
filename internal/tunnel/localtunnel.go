package tunnel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// LocalTunnel is a pure-Go client for a localtunnel-compatible server
// (e.g. localtunnel.me). It implements the standard protocol:
//
//  1. GET <server>/?new  ->  JSON { id, url, port, max_conn_count }  (and
//     optionally an "ip" field; newer servers omit it and clients must
//     fall back to the public URL's host.)
//  2. For each of max_conn_count connections, dial the returned host:port
//     and pipe bytes bidirectionally between that TCP socket and the local
//     server.
//
// Inbound requests on the public URL re-enter the tunnel socket carrying an
// otherwise-ordinary HTTP/1.1 request, which is what gets forwarded byte-for-
// byte to the local server. No WebSocket is involved.
type LocalTunnel struct {
	server    string // e.g. "https://localtunnel.me", no trailing slash
	localPort int

	// info is set once in Start and read by runConn and URL. It is guarded
	// by infoM because URL() may be called from other goroutines while the
	// tunnel is establishing, which the race detector would otherwise flag.
	infoM sync.RWMutex
	info  *tunnelInfo

	// done is closed when the tunnel is closed.
	done    chan struct{}
	closeFn sync.Once
}

// getInfo returns a snapshot of the tunnel info under the read lock.
func (t *LocalTunnel) getInfo() *tunnelInfo {
	t.infoM.RLock()
	defer t.infoM.RUnlock()
	return t.info
}

// tunnelInfo mirrors the JSON returned by the localtunnel server. The
// reference protocol returns { id, url, ip, port, max_conn_count }; the
// current server (https://github.com/localtunnel/server) omits "ip" and the
// client must derive it from the public URL.
type tunnelInfo struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	IP           string `json:"ip"`
	Port         int    `json:"port"`
	MaxConnCount int    `json:"max_conn_count"`
}

// NewLocaltunnel returns a LocalTunnel that will forward to 127.0.0.1:localPort.
// server must be the scheme+host of the server, e.g. "https://localtunnel.me".
func NewLocaltunnel(server string, localPort int) *LocalTunnel {
	return &LocalTunnel{
		server:    strings.TrimRight(server, "/"),
		localPort: localPort,
		done:      make(chan struct{}),
	}
}

// Start requests tunnel info and establishes the tunnel connections. It returns
// the public URL once the tunnel is live. It blocks until the URL is obtained
// or ctx is done. The returned URL continues to serve in the background until
// Close() is called.
func (t *LocalTunnel) Start(ctx context.Context) (string, error) {
	info, err := t.requestInfo(ctx)
	if err != nil {
		return "", err
	}
	t.infoM.Lock()
	t.info = info
	t.infoM.Unlock()

	// Establish the configured number of connections (default 1).
	var wg sync.WaitGroup
	for i := 0; i < info.MaxConnCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t.runConn()
		}()
	}
	// Wait for the tunnel to be considered established. Since connections
	// reconnect on their own, we consider the URL live as soon as the info
	// handshake succeeded.
	return info.URL, nil
}

// requestInfo performs the GET handshake and parses the JSON response.
func (t *LocalTunnel) requestInfo(ctx context.Context) (*tunnelInfo, error) {
	endpoint := t.server + "/?new"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build info request: %w", err)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("localtunnel: server not reachable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("localtunnel server error %s: %s",
			resp.Status, strings.TrimSpace(string(body)))
	}

	var info tunnelInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, fmt.Errorf("localtunnel: decode info: %w", err)
	}
	if info.URL == "" || info.Port == 0 {
		return nil, fmt.Errorf("localtunnel: server returned incomplete info (need url and port): %+v", info)
	}
	if _, err := url.Parse(info.URL); err != nil {
		return nil, fmt.Errorf("localtunnel: invalid url %q: %w", info.URL, err)
	}
	if info.MaxConnCount < 1 {
		info.MaxConnCount = 1
	}

	// If the server omitted "ip" (the current localtunnel.me server does),
	// fall back to the host of the public URL, then to the info-handshake
	// host. This mirrors the reference client: remote_ip || remote_host.
	if info.IP == "" {
		if u, err := url.Parse(info.URL); err == nil && u.Host != "" {
			info.IP = u.Hostname()
		}
		if info.IP == "" && resp.Request != nil && resp.Request.URL != nil {
			info.IP = resp.Request.URL.Hostname()
		}
	}
	if info.IP == "" {
		return nil, fmt.Errorf("localtunnel: could not determine tunnel host (ip missing and URL invalid): %+v", info)
	}
	return &info, nil
}

// runConn maintains a single tunneled connection. It reconnects on error until
// the tunnel is closed. The remote socket is piped byte-for-byte to the local
// HTTP server and back.
func (t *LocalTunnel) runConn() {
	info := t.getInfo() // snapshot once; Start has already set it
	if info == nil {
		return
	}
	localAddr := net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", t.localPort))
	remoteAddr := net.JoinHostPort(info.IP, fmt.Sprintf("%d", info.Port))

	for {
		if t.isClosed() {
			return
		}

		remote, err := net.DialTimeout("tcp", remoteAddr, 10*time.Second)
		if err != nil {
			time.Sleep(750 * time.Millisecond)
			continue
		}
		local, err := net.DialTimeout("tcp", localAddr, 5*time.Second)
		if err != nil {
			_ = remote.Close()
			time.Sleep(750 * time.Millisecond)
			continue
		}

		// Bidirectionally copy bytes. When either side closes, tear down both
		// so the other copy goroutine unblocks and we can reconnect.
		closed := make(chan struct{}, 2)
		copyFrom := func(dst, src net.Conn) {
			_, _ = io.Copy(dst, src)
			closeBoth(local, remote)
			closed <- struct{}{}
		}
		go copyFrom(local, remote)
		go copyFrom(remote, local)

		select {
		case <-t.done:
			closeBoth(local, remote)
			return
		case <-closed:
			// One direction dropped; loop to reconnect.
		}
	}
}

func (t *LocalTunnel) isClosed() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func closeBoth(cs ...net.Conn) {
	for _, c := range cs {
		if c != nil {
			_ = c.Close()
		}
	}
}

// URL returns the public URL once known.
func (t *LocalTunnel) URL() string {
	info := t.getInfo()
	if info == nil {
		return ""
	}
	return info.URL
}

// Close tears down the tunnel.
func (t *LocalTunnel) Close() error {
	t.closeFn.Do(func() { close(t.done) })
	return nil
}
