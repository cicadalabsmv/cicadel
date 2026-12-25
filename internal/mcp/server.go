// Package mcp implements a local JSON-RPC 2.0 Model Context Protocol (MCP)
// server exposing read-only-by-default Cicadel inspection, documentation, and
// verification tools.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

const (
	// DefaultProtocolVersion is the primary MCP protocol version supported by this server.
	DefaultProtocolVersion = "2024-11-05"

	errCodeParseError     = -32700
	errCodeInvalidRequest = -32600
	errCodeMethodNotFound = -32601
	errCodeInvalidParams  = -32602
)

var supportedProtocolVersions = []string{
	"2024-11-05",
	"2025-03-26",
	"2025-06-18",
}

// Options configures the Cicadel MCP server.
type Options struct {
	Dir         string
	AllowMutate bool
	// DevServer pins HTTP tools to the serving instance. Stdio discovers it per call.
	DevServer *devcontrol.Discovery
	In        io.Reader
	Out       io.Writer
	Err       io.Writer
}

// Command parses CLI flags for "cicadel mcp" and runs the stdio MCP server.
func Command(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	if errOut == nil {
		errOut = os.Stderr
	}
	flags := flag.NewFlagSet("mcp", flag.ContinueOnError)
	flags.SetOutput(errOut)
	dir := flags.String("dir", ".", "Cicadel project directory")
	allowMutate := flags.Bool("allow-mutate", false, "allow browser interactions, dev restarts, UI builds during verification and file generation")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if flags.NArg() != 0 {
		return management.UsageError{Err: fmt.Errorf("mcp takes no positional arguments")}
	}
	return Serve(ctx, Options{
		Dir:         *dir,
		AllowMutate: *allowMutate,
		In:          in,
		Out:         out,
		Err:         errOut,
	})
}

// Serve runs the MCP server over opts.In and opts.Out until EOF or ctx cancellation.
func Serve(ctx context.Context, opts Options) error {
	srv, err := NewServer(opts)
	if err != nil {
		return err
	}
	return srv.Serve(ctx)
}

// Server handles MCP JSON-RPC 2.0 messages over stdio and HTTP.
type Server struct {
	dir         string
	allowMutate bool
	devServer   *devcontrol.Discovery
	in          io.Reader
	out         io.Writer
	errOut      io.Writer
	writeMu     sync.Mutex
	tools       map[string]toolEntry
	toolList    []ToolDefinition
}

// NewServer constructs a validated MCP server for opts.
func NewServer(opts Options) (*Server, error) {
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("mcp directory %q is unavailable", dir)
	}
	in := opts.In
	if in == nil {
		in = os.Stdin
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := opts.Err
	if errOut == nil {
		errOut = io.Discard
	}

	s := &Server{
		dir:         absDir,
		allowMutate: opts.AllowMutate,
		devServer:   opts.DevServer,
		in:          in,
		out:         out,
		errOut:      errOut,
	}
	s.registerTools()
	return s, nil
}

// Serve processes newline-delimited JSON-RPC 2.0 requests until EOF or ctx cancellation.
func (s *Server) Serve(ctx context.Context) error {
	type readResult struct {
		line []byte
		err  error
	}

	lines := make(chan readResult)
	go func() {
		defer close(lines)
		reader := bufio.NewReader(s.in)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				lines <- readResult{line: line}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					lines <- readResult{err: err}
				}
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case item, ok := <-lines:
			if !ok {
				return nil
			}
			if item.err != nil {
				return item.err
			}
			trimmed := bytes.TrimSpace(item.line)
			if len(trimmed) == 0 {
				continue
			}
			resp := s.dispatch(ctx, trimmed)
			if resp == nil {
				continue
			}
			if err := s.writeFrame(*resp); err != nil {
				_, _ = fmt.Fprintf(s.errOut, "cicadel mcp: write error: %v\n", err)
				return err
			}
		}
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// dispatch returns nil for notifications. Transports own framing and I/O.
func (s *Server) dispatch(ctx context.Context, raw []byte) *rpcResponse {
	resp := &rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null")}
	fail := func(code int, message string) *rpcResponse {
		resp.Error = &rpcError{Code: code, Message: s.scrubText(message)}
		return resp
	}
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		if !json.Valid(raw) {
			return fail(errCodeParseError, "parse error: "+err.Error())
		}
		return fail(errCodeInvalidRequest, "invalid JSON-RPC 2.0 request")
	}
	if req.ID != nil {
		if !isValidRPCID(req.ID) {
			return fail(errCodeInvalidRequest, "invalid request id")
		}
		resp.ID = req.ID
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		return fail(errCodeInvalidRequest, "invalid JSON-RPC 2.0 request")
	}
	if req.ID == nil {
		return nil
	}

	var rpcErr *rpcError
	switch req.Method {
	case "initialize":
		resp.Result, rpcErr = s.handleInitialize(req.Params)
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		if err := validateOptionalObjectParams(req.Params); err != nil {
			return fail(errCodeInvalidParams, err.Error())
		}
		resp.Result = map[string]any{"tools": s.toolList}
	case "tools/call":
		resp.Result, rpcErr = s.handleToolCall(ctx, req.Params)
	default:
		return fail(errCodeMethodNotFound, fmt.Sprintf("method not found: %s", req.Method))
	}
	if rpcErr != nil {
		resp.Result = nil
		return fail(rpcErr.Code, rpcErr.Message)
	}
	return resp
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type initializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      serverInfo     `json:"serverInfo"`
	Instructions    string         `json:"instructions,omitempty"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

func (s *Server) handleInitialize(rawParams json.RawMessage) (initializeResult, *rpcError) {
	if err := validateOptionalObjectParams(rawParams); err != nil {
		return initializeResult{}, &rpcError{Code: errCodeInvalidParams, Message: err.Error()}
	}
	var params initializeParams
	trimmed := bytes.TrimSpace(rawParams)
	if len(trimmed) > 0 && string(trimmed) != "null" {
		if err := json.Unmarshal(trimmed, &params); err != nil {
			return initializeResult{}, &rpcError{Code: errCodeInvalidParams, Message: "invalid initialize params: " + err.Error()}
		}
	}
	version := DefaultProtocolVersion
	if slices.Contains(supportedProtocolVersions, params.ProtocolVersion) {
		version = params.ProtocolVersion
	}
	mode := "read-only"
	if s.allowMutate {
		mode = "read-write (--allow-mutate enabled)"
	}
	return initializeResult{
		ProtocolVersion: version,
		Capabilities: map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
		},
		ServerInfo: serverInfo{
			Name:    "cicadel",
			Version: detectCicadelVersion(),
		},
		Instructions: fmt.Sprintf("Cicadel local project introspection, offline docs, and verification MCP server (%s).", mode),
	}, nil
}

type callToolParams struct {
	Meta      map[string]any  `json:"_meta,omitempty"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

func (s *Server) handleToolCall(ctx context.Context, rawParams json.RawMessage) (CallToolResult, *rpcError) {
	trimmed := bytes.TrimSpace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return CallToolResult{}, &rpcError{Code: errCodeInvalidParams, Message: "tools/call params must be a JSON object"}
	}
	var params callToolParams
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&params); err != nil {
		return CallToolResult{}, &rpcError{Code: errCodeInvalidParams, Message: "invalid tools/call params: " + err.Error()}
	}
	if strings.TrimSpace(params.Name) == "" {
		return CallToolResult{}, &rpcError{Code: errCodeInvalidParams, Message: "tools/call requires a non-empty tool name"}
	}
	entry, ok := s.tools[params.Name]
	if !ok {
		return CallToolResult{}, &rpcError{Code: errCodeInvalidParams, Message: fmt.Sprintf("unknown tool: %s", params.Name)}
	}
	argsRaw := bytes.TrimSpace(params.Arguments)
	if len(argsRaw) == 0 || string(argsRaw) == "null" {
		argsRaw = []byte("{}")
	} else if argsRaw[0] != '{' {
		return CallToolResult{}, &rpcError{Code: errCodeInvalidParams, Message: "tool arguments must be a JSON object"}
	}
	return entry.handler(ctx, argsRaw)
}

func (s *Server) writeFrame(resp rpcResponse) error {
	payload, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.out.Write(payload)
	return err
}

func validateOptionalObjectParams(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("params must be a JSON object")
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	return nil
}

func isValidRPCID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if string(trimmed) == "null" {
		return true
	}
	var str string
	if json.Unmarshal(trimmed, &str) == nil {
		return true
	}
	var num float64
	return json.Unmarshal(trimmed, &num) == nil
}

func detectCicadelVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Path == "github.com/cicadalabsmv/cicadel" && info.Main.Version != "" && info.Main.Version != "(devel)" {
			v, _, _ := strings.Cut(info.Main.Version, "+")
			return v
		}
		for _, dep := range info.Deps {
			if dep.Path == "github.com/cicadalabsmv/cicadel" {
				v := dep.Version
				if dep.Replace != nil && dep.Replace.Version != "" && dep.Replace.Version != "(devel)" {
					v = dep.Replace.Version
				}
				if v != "" && v != "(devel)" {
					return v
				}
				break
			}
		}
	}
	return "v0.6.0"
}
