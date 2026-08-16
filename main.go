// Command rehook is a fast, local-first webhook catcher and replay TUI.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/Jackson2403/rehook/internal/model"
	"github.com/Jackson2403/rehook/internal/replay"
	"github.com/Jackson2403/rehook/internal/server"
	"github.com/Jackson2403/rehook/internal/store"
	"github.com/Jackson2403/rehook/internal/tui"
	"github.com/Jackson2403/rehook/internal/tunnel"
)

// version is overridable at build time: -ldflags "-X main.version=..."
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "rehook: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		tunnelKind     = flag.String("tunnel", "localtunnel", "tunnel backend: localtunnel or cloudflared")
		port           = flag.Int("port", 8080, "local port to listen on (0 picks a free port)")
		replayTarget   = flag.String("replay-target", replay.DefaultTarget, "local URL to replay requests to")
		dbPath         = flag.String("db", "", "SQLite database path (default ~/.rehook/data.db)")
		cloudflaredBin = flag.String("cloudflared", "", "path to cloudflared binary (default from PATH)")
		showVersion    = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("rehook %s\n", version)
		return nil
	}

	// Validate the tunnel selection up front so a typo fails before any
	// database/server work is done.
	kind, err := tunnel.ParseKind(*tunnelKind)
	if err != nil {
		return err
	}

	// --- database ---------------------------------------------------------
	if *dbPath == "" {
		var err error
		*dbPath, err = store.DefaultDBPath()
		if err != nil {
			return err
		}
	}
	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	// --- local server -----------------------------------------------------
	// Bind the listener up front to reserve the port, then build the server.
	incoming := make(chan model.Webhook, 256)
	srv := server.New(server.Options{
		Store:     st,
		OnWebhook: incoming,
		Status:    200,
	})
	ln, localPort, err := srv.ListenPort(*port)
	if err != nil {
		return err
	}
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Printf("rehook: http server: %v", err)
		}
	}()
	log.Printf("rehook: listening on 127.0.0.1:%d", localPort)

	// --- tunnel -----------------------------------------------------------
	// Kind was validated at the top of run().
	tg, err := tunnel.New(kind, localPort, *cloudflaredBin)
	if err != nil {
		return err
	}
	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	publicURL, err := tg.Start(rootCtx)
	if err != nil {
		_ = tg.Close()
		return err
	}
	defer tg.Close()

	log.Printf("rehook: public URL -> %s", publicURL)
	log.Printf("rehook: replaying captured requests to %s", *replayTarget)

	// --- TUI --------------------------------------------------------------
	replayer := replay.New(replay.Options{Target: *replayTarget, Log: log.Default()})
	m, err := tui.New(tui.Options{
		Store:      st,
		Replayer:   replayer,
		Incoming:   incoming,
		PublicURL:  publicURL,
		LocalPort:  localPort,
		ReplayBase: *replayTarget,
	})
	if err != nil {
		return err
	}

	if err := tui.Run(m); err != nil {
		return err
	}

	// --- teardown ---------------------------------------------------------
	stop() // cancel signal context
	log.Printf("rehook: goodbye")
	return nil
}
