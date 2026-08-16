package tunnel

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sync"
)

// tryCloudflareURL matches the "https://<random>.trycloudflare.com" URL that
// cloudflared prints when a Quick Tunnel is up.
var tryCloudflareURL = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)

// Cloudflared tunnels local HTTP traffic out through the cloudflared binary
// using a Quick Tunnel (no account required). It shells out to:
//
//	cloudflared tunnel --url http://127.0.0.1:<port> --no-autoupdate
//
// and watches its output for the assigned public URL.
type Cloudflared struct {
	localPort int
	binPath   string

	cancel context.CancelFunc
	cmd    *exec.Cmd
	url    string
	urlM   sync.RWMutex
}

// NewCloudflared returns a Cloudflared tunnel forwarding to 127.0.0.1:localPort.
// binPath, when non-empty, overrides the "cloudflared" command name.
func NewCloudflared(localPort int, binPath string) *Cloudflared {
	if binPath == "" {
		binPath = "cloudflared"
	}
	return &Cloudflared{localPort: localPort, binPath: binPath}
}

// Start launches the cloudflared Quick Tunnel and waits (up to ctx deadline)
// for a public URL to appear in the output. On success it returns the URL and
// keeps cloudflared running in the background until Close is called.
func (c *Cloudflared) Start(ctx context.Context) (string, error) {
	if _, err := exec.LookPath(c.binPath); err != nil {
		return "", fmt.Errorf("cloudflared binary not found (%q): %w; install it from https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/ or use --tunnel localtunnel", c.binPath, err)
	}

	ctx, cancel := context.WithCancel(ctx)
	c.cancel = cancel

	cmd := exec.CommandContext(ctx, c.binPath,
		"tunnel",
		"--url", fmt.Sprintf("http://127.0.0.1:%d", c.localPort),
		"--no-autoupdate",
	)
	// cloudflared writes the assigned trycloudflare.com URL to stderr (and
	// other progress to stdout). Merge both into a single pipe so the
	// scanner sees everything. Using StdoutPipe() + cmd.Stderr = cmd.Stdout
	// doesn't work on Windows because cmd.Stdout is nil at that point and
	// gets replaced by the pipe — stderr would be lost. Build the pipe
	// ourselves and hand the write end to both streams.
	pr, pw, err := os.Pipe()
	if err != nil {
		cancel()
		return "", fmt.Errorf("create pipe: %w", err)
	}
	defer pr.Close()
	cmd.Stdout = pw
	cmd.Stderr = pw
	c.cmd = cmd

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		cancel()
		return "", fmt.Errorf("start cloudflared: %w", err)
	}
	// Close the write end in this goroutine once Start returns or the
	// process exits, so cloudflared never blocks on a full pipe. The
	// scanner closes its read end when done.
	defer pw.Close()

	urlCh := make(chan string, 1)
	go c.scan(pr, urlCh)

	select {
	case <-ctx.Done():
		return "", fmt.Errorf("cloudflared: no URL before context done: %w", ctx.Err())
	case u := <-urlCh:
		if u == "" {
			return "", fmt.Errorf("cloudflared exited before assigning a URL")
		}
		c.urlM.Lock()
		c.url = u
		c.urlM.Unlock()
		return u, nil
	}
}

// scan reads cloudflared's output looking for a trycloudflare.com URL. It
// reports the first URL found (non-blocking, since urlCh is buffered to 1) and
// then keeps draining the rest of the output in the background so the process
// never blocks on a full pipe. If the stream ends without a URL it sends the
// empty-string sentinel so Start can report an error.
func (c *Cloudflared) scan(r io.Reader, urlCh chan<- string) {
	sc := bufio.NewScanner(r)
	found := false
	for sc.Scan() {
		if m := tryCloudflareURL.FindString(sc.Text()); m != "" {
			found = true
			select {
			case urlCh <- m:
			default:
				// Already reported; just keep draining.
			}
		}
	}
	if !found {
		select {
		case urlCh <- "": // sentinel: stream ended without a URL
		default:
		}
	}
}

// URL returns the last known public URL.
func (c *Cloudflared) URL() string {
	c.urlM.RLock()
	defer c.urlM.RUnlock()
	return c.url
}

// Close stops the cloudflared process.
func (c *Cloudflared) Close() error {
	if c.cancel != nil {
		c.cancel() // CommandContext kills the process on cancel
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Wait()
	}
	return nil
}
