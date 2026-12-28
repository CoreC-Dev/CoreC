package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"sync"
)

const (
	protoVersion = "2025-06-18"
	serverName   = "corec"
)

var serverVersion = "dev"

// Each dispatched call gets its own context, shared by every preflight
// read and the command, but no cached device or approval state.
type server struct {
	ctx    context.Context
	base   string // CoreC base URL without a trailing slash
	secret string // API secret, sent as a Bearer token
	client *http.Client
	write  bool // whether write-class tools are exposed
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// JSON-RPC error codes used by this server.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
)

type pendingCall struct {
	req     rpcRequest
	key     string
	ctx     context.Context
	cancel  context.CancelFunc
	invalid bool
}

// Read cancellation notifications while an HTTP call is in flight. Dispatch
// remains serial, including queued commands, and stdout has a single writer.
func (s *server) serve(in io.Reader, out io.Writer) error {
	ctx, stop := context.WithCancel(s.context())
	defer stop()
	var pending sync.Map
	queue := make(chan pendingCall, 16)
	done := make(chan error, 1)
	go func() {
		w := bufio.NewWriter(out)
		for call := range queue {
			worker := *s
			worker.ctx = call.ctx
			resp := worker.dispatch(call.req, call.invalid)
			call.cancel()
			if call.key != "" {
				pending.Delete(call.key)
			}
			if resp != nil {
				if err := writeJSON(w, worker.safeMCPResponseFor(call.req, resp)); err != nil {
					stop()
					done <- err
					return
				}
			}
		}
		done <- nil
	}()
	err := enqueueCalls(ctx, in, queue, &pending)
	if err != nil {
		stop()
	}
	close(queue)
	return errors.Join(err, <-done)
}

func enqueueCalls(ctx context.Context, in io.Reader, queue chan<- pendingCall, pending *sync.Map) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var call pendingCall
		call.invalid = jsonv2.Unmarshal(line, &call.req) != nil
		if !call.invalid && call.req.Method == "notifications/cancelled" {
			var p struct {
				ID json.RawMessage `json:"requestId"`
			}
			if jsonv2.Unmarshal(call.req.Params, &p) == nil {
				if f, ok := pending.Load(requestKey(p.ID)); ok {
					f.(context.CancelFunc)()
				}
			}
			continue
		}
		call.ctx, call.cancel = context.WithCancel(ctx)
		if !call.invalid {
			call.key = requestKey(call.req.ID)
		}
		if call.key != "" {
			if _, loaded := pending.LoadOrStore(call.key, call.cancel); loaded {
				call.cancel()
				return errors.New("duplicate pending JSON-RPC id")
			}
		}
		select {
		case queue <- call:
		case <-ctx.Done():
			call.cancel()
			return ctx.Err()
		default:
			call.cancel()
			return errors.New("too many pending JSON-RPC requests")
		}
	}
	return scanner.Err()
}

func requestKey(id json.RawMessage) string {
	var text string
	if len(id) != 0 && id[0] == '"' && json.Unmarshal(id, &text) == nil {
		return "s:" + text
	}
	if len(id) != 0 && (id[0] == '-' || (id[0] >= '0' && id[0] <= '9')) {
		return "n:" + string(id)
	}
	return ""
}

func writeJSON(w *bufio.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		return err
	}
	return w.Flush()
}

// handleLine dispatches one request. A nil result means "notification: no
// response" (JSON-RPC 2.0 requires silence for notifications).
func (s *server) handleLine(line []byte) any {
	var req rpcRequest
	invalid := jsonv2.Unmarshal(line, &req) != nil
	return s.dispatch(req, invalid)
}

func (s *server) dispatch(req rpcRequest, invalid bool) any {
	if invalid {
		return s.fail(nil, codeParseError, "invalid or ambiguous JSON-RPC message")
	}
	if len(req.ID) == 0 {
		return nil
	}
	if requestKey(req.ID) == "" {
		return s.fail(nil, codeInvalidRequest, "invalid JSON-RPC request id")
	}
	if req.JSONRPC != "2.0" {
		return s.fail(req.ID, codeInvalidRequest, `jsonrpc must be "2.0"`)
	}
	if req.Method == "" {
		return s.fail(req.ID, codeInvalidRequest, "method is required")
	}

	switch req.Method {
	case "initialize":
		return s.ok(req.ID, s.initializeResult(protoVersion))
	case "notifications/initialized", "initialized", "notifications/cancelled":
		return nil
	case "ping":
		return s.ok(req.ID, map[string]any{})
	case "tools/list":
		return s.ok(req.ID, map[string]any{"tools": s.toolDefs()})
	case "tools/call":
		return s.handleToolCall(req)
	case "resources/list":
		return s.ok(req.ID, map[string]any{"resources": s.resourceList()})
	case "resources/read":
		return s.readResource(req)
	case "prompts/list":
		return s.ok(req.ID, map[string]any{"prompts": promptCatalog()})
	case "prompts/get":
		return s.getPrompt(req)
	default:
		return s.fail(req.ID, codeMethodNotFound, "method not found: "+req.Method)
	}
}

func (s *server) ok(id json.RawMessage, result any) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func (s *server) fail(id json.RawMessage, code int, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}

// initializeResult builds the very first response: protocol version, server
// identity, and the capabilities this adapter actually implements.
func (s *server) initializeResult(version string) map[string]any {
	return map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools":     map[string]any{},
			"resources": map[string]any{},
			"prompts":   map[string]any{},
		},
		"serverInfo": map[string]any{
			"name":    serverName,
			"version": serverVersion,
		},
	}
}
