package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/CoreC-Dev/CoreC/config"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
	"github.com/CoreC-Dev/CoreC/hub"
	"github.com/CoreC-Dev/CoreC/hub/route"
	"github.com/CoreC-Dev/CoreC/log"
	"github.com/CoreC-Dev/CoreC/transport/parser"

	// Import all drivers and transports (init registration)
	_ "github.com/CoreC-Dev/CoreC/driver/all"
	_ "github.com/CoreC-Dev/CoreC/transport/all"
)

var (
	version     = "dev" // injected via ldflags: -X main.version=<version>
	configPath  string
	logLevel    string
	versionOnly bool
)

func main() {
	os.Exit(run())
}

func run() int {
	flag.StringVar(&configPath, "config", "config.yaml", "path to configuration file")
	flag.StringVar(&configPath, "c", "config.yaml", "path to configuration file (shorthand)")
	check := flag.Bool("check", false, "validate configuration and exit without starting CoreC")
	flag.StringVar(&logLevel, "log-level", "", "override log level (debug, info, warn, error)")
	// -version prints the injected version and exits — the behavioral hook
	// the release workflow's version-consistency guard asserts against:
	// the guard builds with the tag's
	// ldflags and requires the BINARY to report exactly the tag.
	flag.BoolVar(&versionOnly, "version", false, "print version and exit")
	flag.Parse()

	if versionOnly {
		fmt.Println(version)
		return 0
	}

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected argument; use -c <file> to select a configuration or -check -c <file> to validate it")
		return 2
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		reportConfigError(configPath, err)
		return 1
	}
	if *check {
		if err := engine.ValidateRules(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "rule validation failed: %v\n", err)
			return 1
		}
		for _, warning := range config.IdleWarnings(cfg) {
			fmt.Fprintln(os.Stderr, "warning (on startup):", warning)
		}
		fmt.Printf("Configuration valid: %s (static check only; CoreC not started)\n", configPath)
		return 0
	}

	verStr := version
	if verStr != "dev" {
		verStr = "v" + verStr
	}

	fmt.Printf(`
   ____                  ____ 
  / ___|___  _ __ ___   / ___|
 | |   / _ \| '__/ _ \ | |    
 | |__| (_) | | |  __/ | |___ 
  \____\___/|_|  \___|  \____| %s

  IIoT Data Collection and Distribution Core

`, verStr)

	setupLogging(cfg, logLevel)

	// Surface non-blocking idle-mode warnings (no data source / no transport).
	// An empty or API-only config is a valid startup state: the operator is
	// expected to build the full configuration via the Dashboard. Log these
	// after logging is initialized so they flow through the log bus and are
	// visible in the Dashboard's /logs WebSocket stream.
	for _, w := range config.IdleWarnings(cfg) {
		slog.Warn(w)
	}

	slog.Info("registered drivers", "types", core.RegisteredDrivers())
	slog.Info("registered transports", "types", core.RegisteredTransports())

	eng := engine.New()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := eng.Start(ctx, cfg); err != nil {
		slog.Error("failed to start engine", "error", err)
		return 1
	}

	defer func() {
		// Stop accepting API requests before shutting down the engine.
		hub.Stop()
		if err := eng.Stop(); err != nil {
			slog.Error("engine stop error", "error", err)
		}
		slog.Info("CoreC shutdown complete")
	}()

	eng.OnAlert(func(point core.DataPoint, rule core.Rule) {
		slog.Warn("ALERT",
			"rule", rule.Name(),
			"driver", point.Driver,
			"tag", point.Tag,
			"value", point.Value,
		)
	})

	route.SetIngestPreviewer(parser.Previewer{})
	if err := hub.Start(eng, cfg, configPath); err != nil {
		slog.Error("failed to start API server", "listen", cfg.Global.API.Listen, "error", err)
		return 1
	}

	// Wait for shutdown signal. The channel is buffered for two signals:
	// the first triggers the graceful shutdown below; a second one while
	// the graceful stop is still running force-exits the process.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	slog.Info("CoreC is running", "config", configPath)

	sig := <-sigCh
	slog.Info("received signal, shutting down", "signal", sig)
	armForcedExit(sigCh, os.Exit)
	return 0
}

func reportConfigError(path string, err error) {
	fmt.Fprintf(os.Stderr, "failed to load config %q: %v\n", path, err)
	// A referenced tags-file can also be missing. Only suggest creating a
	// configuration if it was the main file that could not be opened.
	if e, ok := errors.AsType[*os.PathError](err); ok && e.Path == path && errors.Is(e, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, `Use -c <file> to select an existing configuration.
For a first run, create a new config.yaml with this local-only API:

global:
  api:
    listen: 127.0.0.1:9090
    secret: ${COREC_API_SECRET}

Set COREC_API_SECRET to a random secret in the process environment.
Run corec -check -c config.yaml before starting with corec -c config.yaml.`)
	}
}

func setupLogging(cfg *core.Config, override string) {
	levelStr := cfg.Global.LogLevel
	if override != "" {
		levelStr = override
	}

	var coreLevel = slog.LevelInfo
	if l, ok := log.ParseLevel(levelStr); ok {
		coreLevel = l
	}

	// Log format defaults to "text" when unset; "json" produces structured
	// JSON lines on stdout (the Event bus payload format is unchanged).
	format := cfg.Global.LogFormat
	if format == "" {
		format = "text"
	}

	// Init installs an ObservableHandler as the global slog logger,
	// so ALL slog.Info/slog.Error calls are captured by the log bus.
	log.Init(coreLevel, format)
}

// armForcedExit watches for a second shutdown signal and force-exits the
// process when one arrives. The graceful shutdown can legitimately take
// tens of seconds (per-component stop timeouts summed over drivers,
// batchers and transports); without this watchdog a stuck stop could
// only be ended with kill -9. exit is
// injected so tests can observe the forced exit without terminating the
// test binary.
func armForcedExit(sigCh <-chan os.Signal, exit func(code int)) {
	go func() {
		sig, ok := <-sigCh
		if !ok {
			return
		}
		slog.Warn("second shutdown signal received, forcing exit", "signal", sig)
		exit(1)
	}()
}
