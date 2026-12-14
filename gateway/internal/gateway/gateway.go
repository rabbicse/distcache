// Package gateway wires the gateway together from a Config: the token
// store, the upstream client, the API and the listeners. The command and
// the end-to-end tests both start it through here.
package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"

	"github.com/rabbicse/distcache/gateway/internal/api"
	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/config"
	"github.com/rabbicse/distcache/gateway/internal/transport"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// Gateway is a configured, listening gateway.
type Gateway struct {
	cfg    *config.Config
	log    *slog.Logger
	tokens *auth.Store
	up     *upstream.Client
	api    *api.Server
	certs  *transport.Certs
	srv    *transport.Server
	devPEM []byte
}

// New loads the tokens and certificate and binds the listeners.
func New(cfg *config.Config, log *slog.Logger) (*Gateway, error) {
	g := &Gateway{cfg: cfg, log: log}
	var err error
	if g.tokens, err = auth.LoadFile(cfg.TokenFile); err != nil {
		return nil, err
	}
	if g.tokens.Len() == 0 {
		log.Warn("the token file has no tokens: every API request will be refused")
	}
	if cfg.DevSelfSigned {
		host, _, _ := net.SplitHostPort(cfg.Listen)
		g.certs, g.devPEM, err = transport.DevSelfSigned(append([]string{host}, cfg.DevHosts...)...)
		if err != nil {
			return nil, err
		}
		log.Warn("DEV ONLY: serving a generated self-signed certificate; clients must trust it explicitly. Do not use in production.",
			"sha256", g.certs.Fingerprint())
		if cfg.DevCertOut != "" {
			if err := os.WriteFile(cfg.DevCertOut, g.devPEM, 0o644); err != nil {
				return nil, fmt.Errorf("dev-cert-out: %w", err)
			}
		}
	} else if g.certs, err = transport.LoadCerts(cfg.TLSCert, cfg.TLSKey); err != nil {
		return nil, err
	}
	creds := upstream.Credentials{User: cfg.UpstreamUser, Password: cfg.UpstreamPassword}
	if g.up, err = upstream.New(upstream.Options{
		Addrs:       cfg.Upstreams,
		Credentials: creds,
		PoolSize:    cfg.UpstreamPoolSize,
		DialTimeout: cfg.UpstreamTimeout,
		Logger:      log,
	}); err != nil {
		return nil, err
	}
	g.api = api.New(api.Config{
		Credentials:        creds,
		MaxBody:            int64(cfg.MaxBody),
		MaxValue:           int(cfg.MaxValue),
		MaxKey:             cfg.MaxKey,
		MaxMGet:            cfg.MaxMGet,
		MaxBatch:           cfg.MaxBatch,
		CompressMin:        int(cfg.CompressMin),
		DisableCompression: !cfg.Compress,
		MaxTTL:             cfg.MaxTTL,
		RequestTimeout:     cfg.RequestTimeout,
		KeepAlive:          cfg.KeepAlive,
		MaxStreams:         cfg.MaxStreams,
		CORSOrigins:        cfg.CORSOrigins,
		Logger:             log,
	}, g.up, g.tokens)
	if g.srv, err = transport.Listen(transport.Options{
		Addr:    cfg.Listen,
		Certs:   g.certs,
		Handler: g.api.Handler(),
		HTTP3:   cfg.HTTP3,
		Logger:  log,
	}); err != nil {
		_ = g.up.Close() // nothing was served
		return nil, err
	}
	return g, nil
}

// Addr is the TCP listen address.
func (g *Gateway) Addr() net.Addr { return g.srv.Addr() }

// HTTP3 reports whether HTTP/3 is served.
func (g *Gateway) HTTP3() bool { return g.srv.HTTP3() }

// ClientTLS returns a client TLS config that trusts the gateway's
// certificate when it is a generated dev one, else the system roots.
func (g *Gateway) ClientTLS() *tls.Config {
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if g.devPEM != nil {
		if pool, err := g.certs.Pool(); err == nil {
			conf.RootCAs = pool
		}
	}
	return conf
}

// Serve logs the startup line and serves until Shutdown.
func (g *Gateway) Serve() error {
	g.log.Info("distcache-gateway listening",
		"addr", g.srv.Addr().String(),
		"http3", g.srv.HTTP3(),
		"upstream", g.cfg.Upstreams.String(),
		"upstream_user", upstream.Credentials{User: g.cfg.UpstreamUser}.String(),
		"upstream_auth", g.cfg.UpstreamPassword != "",
		"tokens", g.tokens.Len(),
		"cors_origins", g.cfg.CORSOrigins.String(),
	)
	err := g.srv.Serve()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// Reload re-reads the token file and the certificate files. Each keeps its
// previous state when its reload fails.
func (g *Gateway) Reload() error {
	errs := []error{g.tokens.Reload(), g.certs.Reload()}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	g.log.Info("reloaded tokens and certificate", "tokens", g.tokens.Len())
	return nil
}

// Shutdown ends event streams, stops the listeners gracefully within ctx
// and closes the upstream connections.
func (g *Gateway) Shutdown(ctx context.Context) error {
	g.api.CloseStreams()
	err := g.srv.Shutdown(ctx)
	_ = g.up.Close() // after the listeners: no request is using it
	return err
}
