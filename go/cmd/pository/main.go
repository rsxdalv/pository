// Command pository is the Go server. Usage: pository [config.yaml]
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/rsxdalv/pository/go/internal/config"
	"github.com/rsxdalv/pository/go/internal/js"
	"github.com/rsxdalv/pository/go/internal/logx"
	"github.com/rsxdalv/pository/go/internal/server"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Fatal error:", err)
		os.Exit(1)
	}
}

// listen opens the socket(s) Fastify would for this bind address.
func listen(host, port string) ([]net.Listener, error) {
	hosts := []string{host}
	if host == "localhost" {
		// Fastify listens on every address "localhost" resolves to.
		if addrs, err := net.LookupHost(host); err == nil && len(addrs) > 0 {
			hosts = addrs
		}
	}
	var out []net.Listener
	var first error
	for _, h := range hosts {
		network := "tcp"
		if ip := net.ParseIP(h); ip != nil && ip.To4() != nil {
			network = "tcp4" // plain "tcp" would also take IPv6 for 0.0.0.0
		}
		l, err := net.Listen(network, net.JoinHostPort(h, port))
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, first
	}
	return out, nil
}

func run() error {
	path := ""
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	logger, err := logx.New(cfg.LogPath())
	if err != nil {
		return err
	}
	defer logger.Close()
	logger.Info("Starting pository", "config", config.Redact(cfg.Raw))

	app, err := server.New(cfg, logger)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           app,
		ReadHeaderTimeout: 60 * time.Second,
		IdleTimeout:       72 * time.Second,
		MaxHeaderBytes:    12 << 10, // Go adds 4 KiB; Node allows 16 KiB
		ErrorLog:          log.New(io.Discard, "", 0),

		DisableGeneralOptionsHandler: true,
	}
	cert, key, useTLS := cfg.TLS()
	if useTLS {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return err
		}
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{pair}, NextProtos: []string{"http/1.1"}}
		logger.Info("TLS enabled")
	}

	go app.Backfill()

	port := cfg.Port()
	address := cfg.BindAddress() + ":" + js.FormatNumber(port)
	listeners, err := listen(cfg.BindAddress(), strconv.Itoa(int(port)))
	if err != nil {
		logger.Error("Failed to start server", "error", "Error: "+err.Error())
		logger.Close()
		os.Exit(1)
	}
	if cfg.BindAddress() == "::" {
		app.MappedIPv4 = true
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	failed := make(chan error, len(listeners))
	for _, l := range listeners {
		if useTLS {
			l = tls.NewListener(l, srv.TLSConfig)
		}
		go func(l net.Listener) {
			if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}(l)
	}
	logger.Info("Server listening on " + address)

	select {
	case err := <-failed:
		return err
	case <-stop:
	}
	logger.Info("Shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}
