package tunnel

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// writeFakeCloudflared creates a fake executable at dir/cloudflared that prints
// a trycloudflare.com URL after a short delay, mimicking a real Quick Tunnel.
func writeFakeCloudflared(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		script := "@echo off\r\nping -n 2 127.0.0.1 >nul\r\necho Your quick tunnel url is https://deadbeef.trycloudflare.com\r\n"
		writeTestFile(t, filepath.Join(dir, "cloudflared.bat"), script)
		return
	}
	script := "#!/bin/sh\nsleep 0.1\necho 'Your quick tunnel url is https://deadbeef.trycloudflare.com'\nwhile true; do sleep 1; done\n"
	writeTestFile(t, filepath.Join(dir, "cloudflared"), script)
}

func TestCloudflaredStartGetsURL(t *testing.T) {
	dir := t.TempDir()
	writeFakeCloudflared(t, dir)
	bin := "cloudflared"
	if runtime.GOOS == "windows" {
		bin = "cloudflared.bat"
	}
	bin = filepath.Join(dir, bin)

	c := NewCloudflared(9999, bin)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	url, err := c.Start(ctx)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if url != "https://deadbeef.trycloudflare.com" {
		t.Errorf("url = %q", url)
	}
	if c.URL() != url {
		t.Errorf("URL() = %q", url)
	}
	_ = c.Close()
}

func TestCloudflaredExitsWithoutURL(t *testing.T) {
	// Fake binary that exits immediately without printing a URL.
	dir := t.TempDir()
	script := "@echo off\r\n@exit /b 0\r\n"
	if runtime.GOOS != "windows" {
		script = "#!/bin/sh\nexit 0\n"
	}
	name := "cloudflared"
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}
	writeTestFile(t, filepath.Join(dir, name+ext), script)

	c := NewCloudflared(9999, filepath.Join(dir, name+ext))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Start(ctx); err == nil {
		t.Fatal("expected error when cloudflared exits without a URL")
	}
}

func TestCloudflaredBinaryMissing(t *testing.T) {
	c := NewCloudflared(9999, filepath.Join(t.TempDir(), "definitely-missing"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := c.Start(ctx); err == nil {
		t.Fatal("expected error for missing binary")
	}
}
