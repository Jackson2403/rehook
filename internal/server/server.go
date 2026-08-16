// Package server provides the local HTTP server that catches webhook
// payloads, persists them, and forwards them into the TUI.
package server

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/Jackson2403/rehook/internal/model"
	"github.com/Jackson2403/rehook/internal/store"
)

// defaultBodyLimit caps the amount of request body ReHook will buffer and
// persist, protecting the DB from unbounded payloads.
const defaultBodyLimit = 5 << 20 // 5 MiB

// Server is the local catch-all HTTP server.
type Server struct {
	srv       *http.Server
	store     *store.Store
	bodyLimit int64

	// Outgoing receives a copy of every persisted Webhook. The TUI drains it
	// to render live updates. Non-blocking on send, so slow renderers never
	// stall ingest.
	Outgoing chan<- model.Webhook
	// Status is the HTTP status sent back to webhook senders once a request
	// is fully captured and persisted.
	Status int
}

// Options configures the server.
type Options struct {
	Store     *store.Store
	OnWebhook chan<- model.Webhook
	Status    int
	BodyLimit int64
}

// New builds a Server bound to options.
func New(opts Options) *Server {
	status := opts.Status
	if status == 0 {
		status = http.StatusOK
	}
	limit := opts.BodyLimit
	if limit <= 0 {
		limit = defaultBodyLimit
	}
	return &Server{
		store:     opts.Store,
		Outgoing:  opts.OnWebhook,
		Status:    status,
		bodyLimit: limit,
	}
}

// Handler returns the catch-all handler. It can be mounted anywhere, but by
// default it is used directly as the mux for the local server.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.handle)
}

// handle captures a request: read+bound the body, persist it, notify the TUI,
// and reply with s.Status.
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	body, err := io.ReadAll(io.LimitReader(r.Body, s.bodyLimit+1))
	if err != nil {
		log.Printf("rehook: error reading body: %v", err)
		http.Error(w, "failed to read body", http.StatusInternalServerError)
		return
	}
	if int64(len(body)) > s.bodyLimit {
		log.Printf("rehook: body exceeds limit (%d bytes), truncated", s.bodyLimit)
		body = body[:s.bodyLimit]
	}

	wh := model.NewWebhook(r, string(body), s.Status)
	id, err := s.store.Insert(wh)
	if err != nil {
		log.Printf("rehook: failed to persist webhook: %v", err)
		http.Error(w, "failed to persist", http.StatusInternalServerError)
		return
	}
	wh.ID = id

	if s.Outgoing != nil {
		// Non-blocking send: a slow TUI renderer must never block ingest.
		select {
		case s.Outgoing <- wh:
		default:
		}
	}

	w.WriteHeader(s.Status)
	// Minimal JSON acknowledgement so tools like curl see a useful response.
	fmt.Fprintf(w, `{"ok":true,"id":%d,"status":%d,"received_ms":%d}`,
		id, s.Status, time.Since(start).Milliseconds())
}

// ListenPort binds either a fixed or ephemeral (port 0) TCP listener on the
// given port and returns it plus the actual bound port. Call Serve afterwards
// to start accepting requests. The tunnel is started against the returned
// port, which is why the listener is returned rather than serving immediately.
//
// The listener is bound to 127.0.0.1 (loopback) only. The tunnel relays
// public traffic into the local server over the loopback interface, so binding
// to all interfaces would expose the raw catch endpoint directly to the LAN
// for no benefit.
func (s *Server) ListenPort(port int) (net.Listener, int, error) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, 0, fmt.Errorf("listen on %s: %w", addr, err)
	}
	s.srv = &http.Server{Handler: s.Handler()}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

// Serve runs the server over an already-bound listener.
func (s *Server) Serve(ln net.Listener) error {
	return s.srv.Serve(ln)
}

// Shutdown gracefully stops the HTTP server.
func (s *Server) Shutdown() error {
	if s.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}
