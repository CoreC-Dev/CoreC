// Package main implements corec-mcp: a stateless Model Context Protocol
// adapter that exposes a running CoreC instance to AI agents.
//
// REST requests authenticate with the API secret. Control tools are opt-in;
// only verified, revision-bound writes can reach the control plane.
//
// Usage:
//
//	corec-mcp -url http://127.0.0.1:8080
//	corec-mcp -url ... -allow-write
//
// The secret may also come from COREC_API_SECRET. Transport is stdio
// (newline-delimited JSON-RPC 2.0), which is what local MCP clients use.
package main

import (
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// defaultTimeout bounds one control-plane round trip.
const defaultTimeout = 30 * time.Second

var version = "dev" // injected via ldflags: -X main.version=<version>

func main() {
	var (
		baseURL    = flag.String("url", "", "CoreC API base URL, e.g. http://127.0.0.1:8080 (required)")
		secret     = flag.String("secret", "", "CoreC API secret (or set COREC_API_SECRET)")
		allowWrite = flag.Bool("allow-write", false, "expose write tools (default: read-only)")
		timeout    = flag.Duration("timeout", defaultTimeout, "per-request HTTP timeout")
	)
	flag.Parse()

	serverVersion = version

	if *baseURL == "" {
		fmt.Fprintln(os.Stderr, "corec-mcp: -url is required (e.g. http://127.0.0.1:8080)")
		os.Exit(2)
	}
	if u, err := url.Parse(*baseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		fmt.Fprintln(os.Stderr, "corec-mcp: invalid -url (want http(s)://host:port without credentials, query or fragment)")
		os.Exit(2)
	}

	key := *secret
	if key == "" {
		key = os.Getenv("COREC_API_SECRET")
	}
	if strings.TrimSpace(key) == "" {
		fmt.Fprintln(os.Stderr, "corec-mcp: no API secret: pass -secret or set COREC_API_SECRET")
		os.Exit(2)
	}

	srv := &server{
		base:   strings.TrimRight(*baseURL, "/"),
		secret: key,
		client: &http.Client{Timeout: *timeout},
		write:  *allowWrite,
	}
	if !*allowWrite {
		fmt.Fprintln(os.Stderr, "corec-mcp: read-only mode (pass -allow-write to enable control tools)")
	} else {
		fmt.Fprintln(os.Stderr, "corec-mcp: write tools enabled; this server does not obtain human approval. Never retry an unknown write automatically.")
	}
	if err := srv.serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "corec-mcp: %v\n", err)
		os.Exit(1)
	}
}
