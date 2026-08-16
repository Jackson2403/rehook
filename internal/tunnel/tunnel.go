// Package tunnel exposes the tunneling backends that give ReHook a temporary
// public URL. Two backends are provided behind a common interface:
//
//   - localtunnel: a pure-Go client for localtunnel.me servers (no binary, default)
//   - cloudflared:  shells out to the cloudflared Quick Tunnel CLI (opt-in)
package tunnel

import (
	"context"
	"fmt"
)

// Kind selects which tunnel backend to use.
type Kind string

const (
	// KindLocaltunnel is the default backend. It needs no external binary.
	KindLocaltunnel Kind = "localtunnel"
	// KindCloudflared shells out to the cloudflared CLI (Quick Tunnel).
	KindCloudflared Kind = "cloudflared"
)

// ParseKind maps a CLI flag value to a Kind.
func ParseKind(s string) (Kind, error) {
	switch Kind(s) {
	case KindLocaltunnel:
		return KindLocaltunnel, nil
	case KindCloudflared:
		return KindCloudflared, nil
	default:
		return "", fmt.Errorf("unknown tunnel kind %q (must be %q or %q)",
			s, KindLocaltunnel, KindCloudflared)
	}
}

// Tunnel represents a running public tunnel.
type Tunnel interface {
	// Start establishes the tunnel and blocks until it has a public URL, the
	// tunnel fails, or ctx is cancelled. On success it returns the public
	// URL. Implementations continue serving in the background until Close is
	// called.
	Start(ctx context.Context) (string, error)

	// URL returns the last known public URL ("" until Start succeeds).
	URL() string

	// Close tears down the tunnel and any background goroutines.
	Close() error
}
