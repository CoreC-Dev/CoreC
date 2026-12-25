package route

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"time"

	"github.com/CoreC-Dev/CoreC/log"
)

// serverShutdownTimeout is the maximum time CloseServer waits for in-flight
// requests to finish during a graceful shutdown before forcefully closing
// remaining connections.
const serverShutdownTimeout = 10 * time.Second

// ReCreateServer logs startup failures instead of returning them.
//
// Deprecated: use ReCreateServerWithError and handle the returned error.
func ReCreateServer(cfg *Config) {
	if err := ReCreateServerWithError(cfg); err != nil {
		log.Errorln("%v", err)
	}
}

// ReCreateServerWithError reports startup failures before publishing a new
// handler. Reloading the same address only replaces the handler.
func ReCreateServerWithError(cfg *Config) error {
	serverMu.Lock()
	defer serverMu.Unlock()

	if cfg == nil || cfg.Addr == "" {
		closeAPILocked()
		return nil
	}
	if cfg.Secret == "" {
		return fmt.Errorf("API server refusing to start: api.secret is empty")
	}

	reuse := httpServer != nil && serverListener != nil && serverAddr == cfg.Addr
	if !reuse {
		server, ln, err := listenAPI(cfg)
		if err != nil {
			return err
		}
		closeAPILocked()
		httpServer = server
		serverListener = ln
		serverAddr = cfg.Addr
	} else if serverCancel != nil {
		serverCancel()
	}

	now := time.Now()
	startTime.Store(&now)

	// Create a lifecycle context for this server instance. It is
	// cancelled when ReCreateServer or CloseServer is called again,
	// stopping background goroutines (e.g. rate-limiter eviction).
	ctx, cancel := context.WithCancel(context.Background())
	serverCancel = cancel

	// Determine pprof configuration. PprofDisabled defaults to false
	// (pprof enabled). When PprofAddr is set, pprof
	// runs on a separate server and is NOT registered on the main router.
	pprofOnMain := !cfg.PprofDisabled && cfg.PprofAddr == ""

	// Build the new router and swap it atomically. If the server is
	// already listening on the same address, this is the ONLY change —
	// the listener and http.Server stay alive, achieving zero-downtime.
	newHandler := router(ctx, cfg.Secret, cfg.AllowedOrigins, cfg.RateLimitPerSec, pprofOnMain, cfg.MetricsAddr != "")
	h := http.Handler(newHandler)
	handlerPtr.Store(&h)

	if reuse {
		log.Infoln("API server hot-reloaded at %s (zero-downtime handler swap)", cfg.Addr)
		return nil
	}

	go serveAPI(httpServer, serverListener, cfg.Addr)
	startPprofServer(cfg)
	startMetricsServer(cfg)
	return nil
}

func closeAPILocked() {
	if serverCancel != nil {
		serverCancel()
		serverCancel = nil
	}
	if httpServer != nil {
		_ = httpServer.Close()
		httpServer = nil
	}
	if serverListener != nil {
		_ = serverListener.Close()
		serverListener = nil
	}
	serverAddr = ""
	handlerPtr.Store(nil)
}

func listenAPI(cfg *Config) (*http.Server, net.Listener, error) {
	rht, rt, wt, it := resolveTimeouts(cfg)
	server := &http.Server{
		Handler:           atomicHandler{},
		ReadHeaderTimeout: rht,
		ReadTimeout:       rt,
		WriteTimeout:      wt,
		IdleTimeout:       it,
	}
	if cfg.TLSCert != "" || cfg.TLSKey != "" {
		if cfg.TLSCert == "" || cfg.TLSKey == "" {
			return nil, nil, fmt.Errorf("API TLS requires both api.tls-cert and api.tls-key")
		}
		cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			return nil, nil, fmt.Errorf("load API TLS certificate and key: %w", err)
		}
		server.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return nil, nil, fmt.Errorf("API server failed to bind %s: %w", cfg.Addr, err)
	}
	return server, ln, nil
}

// startMetricsServer starts the dedicated credential-free /metrics
// server when MetricsAddr is configured. It has NO authentication, so a
// non-loopback bind is refused fail-closed: only loopback addresses
// (127.0.0.1, ::1, localhost) are accepted.
func startMetricsServer(cfg *Config) {
	if cfg.MetricsAddr == "" {
		return
	}
	if !isLoopbackAddr(cfg.MetricsAddr) {
		log.Errorln("metrics server refusing to start on non-loopback address %s: "+
			"the dedicated metrics endpoint has no authentication and must be bound to a "+
			"loopback interface only (e.g. 127.0.0.1:<port> or localhost:<port>). "+
			"Leave metrics-addr empty to serve /metrics behind the authenticated main API.",
			cfg.MetricsAddr)
		return
	}
	pprofMu.Lock()
	if metricsServer != nil {
		_ = metricsServer.Close()
	}
	mMux := http.NewServeMux()
	mMux.HandleFunc("/metrics", promMetrics)
	metricsServer = &http.Server{
		Addr:              cfg.MetricsAddr,
		Handler:           mMux,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		ReadTimeout:       defaultReadTimeout,
	}
	srv := metricsServer
	pprofMu.Unlock()
	go func() {
		log.Infoln("metrics server listening at %s (no auth, /metrics only)", cfg.MetricsAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Errorln("metrics server error: %v", err)
		}
	}()
}

// resolveTimeouts applies configured timeouts, falling back to defaults
// for any non-positive value.
func resolveTimeouts(cfg *Config) (rht, rt, wt, it time.Duration) {
	rht = cfg.ReadHeaderTimeout
	if rht <= 0 {
		rht = defaultReadHeaderTimeout
	}
	rt = cfg.ReadTimeout
	if rt <= 0 {
		rt = defaultReadTimeout
	}
	wt = cfg.WriteTimeout
	if wt <= 0 {
		wt = defaultWriteTimeout
	}
	it = cfg.IdleTimeout
	if it <= 0 {
		it = defaultIdleTimeout
	}
	return rht, rt, wt, it
}

// serveAPI runs the HTTP server in a background goroutine. It logs
// listen/startup messages and any serve errors.
func serveAPI(server *http.Server, ln net.Listener, addr string) {
	log.Infoln("RESTful API listening at %s", addr)
	var err error
	if server.TLSConfig != nil {
		log.Infoln("TLS enabled — using HTTPS")
		err = server.ServeTLS(ln, "", "")
	} else {
		err = server.Serve(ln)
	}
	if err != nil && err != http.ErrServerClosed {
		log.Errorln("RESTful API error: %v", err)
	}
}

// startPprofServer starts a separate pprof server if PprofAddr is
// configured. This keeps profiling endpoints off the main API port
// and does NOT require authentication, so it must be bound to a
// loopback interface only.
//
// The separate pprof server has no authentication, so it
// must only bind to a loopback address. A non-loopback PprofAddr (e.g.
// 0.0.0.0:6060 or a public IP) is refused to prevent exposing profiling
// endpoints — which leak goroutine stacks, heap profiles, and CPU data —
// to the network. The gate is fail-closed: anything that cannot be
// verified as loopback is rejected.
func startPprofServer(cfg *Config) {
	if cfg.PprofAddr == "" || cfg.PprofDisabled {
		return
	}
	if !isLoopbackAddr(cfg.PprofAddr) {
		log.Errorln("pprof server refusing to start on non-loopback address %s: "+
			"the separate pprof server has no authentication and must be bound to a "+
			"loopback interface only (e.g. 127.0.0.1:<port> or localhost:<port>). "+
			"Use PprofDisabled to disable pprof, or leave PprofAddr empty to register "+
			"pprof behind the authenticated main API.", cfg.PprofAddr)
		return
	}
	pprofMu.Lock()
	if pprofServer != nil {
		_ = pprofServer.Close()
	}
	pMux := http.NewServeMux()
	pMux.HandleFunc("/debug/pprof/", pprof.Index)
	pMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	pMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	pMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	pMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	pprofServer = &http.Server{
		Addr:              cfg.PprofAddr,
		Handler:           pMux,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		ReadTimeout:       defaultReadTimeout,
	}
	srv := pprofServer
	pprofMu.Unlock()
	go func() {
		log.Infoln("pprof server listening at %s (no auth)", cfg.PprofAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Errorln("pprof server error: %v", err)
		}
	}()
}

func CloseServer() error {
	serverMu.Lock()
	defer serverMu.Unlock()
	// Cancel the server's lifecycle context to stop background goroutines
	// (e.g. rate-limiter eviction loop).
	if serverCancel != nil {
		serverCancel()
		serverCancel = nil
	}
	if httpServer == nil {
		// Still close pprof/metrics servers if they exist
		pprofMu.Lock()
		if pprofServer != nil {
			_ = pprofServer.Close()
			pprofServer = nil
		}
		if metricsServer != nil {
			_ = metricsServer.Close()
			metricsServer = nil
		}
		pprofMu.Unlock()
		return nil
	}
	// Graceful shutdown: stop accepting new connections and give in-flight
	// requests up to serverShutdownTimeout to complete. This avoids killing
	// active requests (and in-progress WebSocket handshakes) mid-flight,
	// which httpServer.Close() would do abruptly. When the context expires,
	// Shutdown closes any remaining connections.
	ctx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
	defer cancel()
	err := httpServer.Shutdown(ctx)
	httpServer = nil
	if serverListener != nil {
		_ = serverListener.Close()
		serverListener = nil
	}
	serverAddr = ""
	handlerPtr.Store(nil)

	// Also close the pprof/metrics servers if running.
	pprofMu.Lock()
	if pprofServer != nil {
		_ = pprofServer.Close()
		pprofServer = nil
	}
	if metricsServer != nil {
		_ = metricsServer.Close()
		metricsServer = nil
	}
	pprofMu.Unlock()

	return err
}

// isLoopbackAddr reports whether addr (a host:port string) binds only to a
// loopback interface. It accepts explicit loopback IPs (127.0.0.1, ::1) and
// the literal hostname "localhost". It rejects:
//   - empty hosts (":port" binds all interfaces),
//   - non-loopback IPs (0.0.0.0, 192.168.x.x, public IPs),
//   - arbitrary hostnames, which could resolve to a non-loopback address and
//     cannot be verified statically (fail-closed).
//
// Used to gate the unauthenticated separate pprof and metrics servers.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false // arbitrary hostname; cannot verify statically
	}
	return ip.IsLoopback()
}
