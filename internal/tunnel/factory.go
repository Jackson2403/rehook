package tunnel

import (
	"fmt"
)

// New constructs the requested tunnel backend.
//
// localPort is the port of the local ReHook catch server that the tunnel must
// forward requests to.
//
// cloudflaredPath, when non-empty, is used instead of the "cloudflared" name
// when locating the binary for KindCloudflared.
func New(kind Kind, localPort int, cloudflaredPath string) (Tunnel, error) {
	switch kind {
	case KindLocaltunnel:
		return NewLocaltunnel(defaultLocaltunnelServer, localPort), nil
	case KindCloudflared:
		return NewCloudflared(localPort, cloudflaredPath), nil
	default:
		return nil, fmt.Errorf("unsupported tunnel kind %q", kind)
	}
}

// defaultLocaltunnelServer is the public localtunnel server used when the
// user has not overridden the localtunnel server base URL.
const defaultLocaltunnelServer = "https://localtunnel.me"
