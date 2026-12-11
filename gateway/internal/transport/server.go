// Package transport runs the gateway's listeners: HTTP/1.1 and HTTP/2 over
// TLS on a TCP port, and HTTP/3 over QUIC (quic-go, see http3.go) on the
// same port number over UDP, advertised to TCP clients with Alt-Svc so they
// can switch. It also builds clients for each protocol, for the tests and
// the benchmark.
package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// ErrNoHTTP3 is returned when HTTP/3 is required but not compiled in.
var ErrNoHTTP3 = errors.New("HTTP/3 is not available in this build (no HTTP/3 implementation registered; see internal/transport/http3.go)")

// Options configure a Server.
type Options struct {
	// Addr is the TCP (and UDP, for HTTP/3) listen address.
	Addr string
	// Certs provides the TLS certificate.
	Certs *Certs
	// Handler serves every request.
	Handler http.Handler
	// HTTP3 is "auto" (on when available), "on" (fail when unavailable) or
	// "off".
	HTTP3 string
	// Logger receives listener events; nil discards.
	Logger *slog.Logger
}

// Server is the gateway's listeners.
type Server struct {
	hs     *http.Server
	ln     net.Listener
	h3     HTTP3Server
	altSvc string
	log    *slog.Logger
}

// Listen binds the listeners; Serve starts serving.
func Listen(opts Options) (*Server, error) {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if opts.Certs == nil {
		return nil, errors.New("transport: TLS is required")
	}
	switch opts.HTTP3 {
	case "", "auto", "on", "off":
	default:
		return nil, fmt.Errorf("transport: http3 must be auto, on or off, not %q", opts.HTTP3)
	}
	if opts.HTTP3 == "on" && !HTTP3Available() {
		return nil, ErrNoHTTP3
	}
	ln, err := net.Listen("tcp", opts.Addr)
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, log: log}
	handler := opts.Handler
	if HTTP3Available() && opts.HTTP3 != "off" {
		h3, err := NewHTTP3Server(ln.Addr().String(), opts.Certs.TLSConfig(), opts.Handler)
		switch {
		case err != nil && opts.HTTP3 == "on":
			_ = ln.Close() // giving up on both listeners
			return nil, fmt.Errorf("transport: HTTP/3 listener: %w", err)
		case err != nil:
			log.Warn("HTTP/3 listener failed; serving HTTP/2 and HTTP/1.1 only", "err", err)
		default:
			s.h3 = h3
			_, port, _ := net.SplitHostPort(h3.Addr().String())
			s.altSvc = `h3=":` + port + `"; ma=86400`
			handler = advertise(s.altSvc, handler)
		}
	} else if opts.HTTP3 != "off" {
		log.Info("HTTP/3 not available in this build; serving HTTP/2 and HTTP/1.1 over TLS")
	}
	protos := new(http.Protocols)
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	s.hs = &http.Server{
		Handler:           handler,
		TLSConfig:         opts.Certs.TLSConfig(),
		Protocols:         protos,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		// TLS handshake failures from scanners are routine: debug level.
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	return s, nil
}

// advertise adds Alt-Svc to responses sent over TCP.
func advertise(value string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor < 3 {
			w.Header().Set("Alt-Svc", value)
		}
		next.ServeHTTP(w, r)
	})
}

// Addr is the TCP listen address.
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// HTTP3 reports whether HTTP/3 is served.
func (s *Server) HTTP3() bool { return s.h3 != nil }

// AltSvc returns the Alt-Svc header value, or "" without HTTP/3.
func (s *Server) AltSvc() string { return s.altSvc }

// Serve serves until Shutdown; it returns http.ErrServerClosed then.
func (s *Server) Serve() error {
	errc := make(chan error, 1)
	if s.h3 != nil {
		go func() {
			if err := s.h3.Serve(); err != nil {
				errc <- fmt.Errorf("HTTP/3: %w", err)
			}
		}()
	}
	go func() { errc <- s.hs.ServeTLS(s.ln, "", "") }()
	return <-errc
}

// Shutdown stops both listeners gracefully, waiting up to ctx for requests
// in flight. Event streams end when ctx does.
func (s *Server) Shutdown(ctx context.Context) error {
	var errs []error
	if s.h3 != nil {
		errs = append(errs, s.h3.Shutdown(ctx))
	}
	if err := s.hs.Shutdown(ctx); err != nil {
		errs = append(errs, err)
		_ = s.hs.Close() // force the long-lived streams closed
	}
	return errors.Join(errs...)
}

// NewClient returns an HTTP client that speaks only proto ("h1", "h2" or
// "h3") over TLS with tlsConf.
func NewClient(proto string, tlsConf *tls.Config, timeout time.Duration) (*http.Client, error) {
	var rt http.RoundTripper
	switch proto {
	case "h1", "h2":
		p := new(http.Protocols)
		if proto == "h1" {
			p.SetHTTP1(true)
		} else {
			p.SetHTTP2(true)
		}
		rt = &http.Transport{
			TLSClientConfig:     tlsConf.Clone(),
			Protocols:           p,
			MaxIdleConnsPerHost: 1024,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		}
	case "h3":
		if NewHTTP3Transport == nil {
			return nil, ErrNoHTTP3
		}
		rt = NewHTTP3Transport(tlsConf.Clone())
	default:
		return nil, fmt.Errorf("transport: protocol must be h1, h2 or h3, not %q", proto)
	}
	return &http.Client{Transport: rt, Timeout: timeout}, nil
}
