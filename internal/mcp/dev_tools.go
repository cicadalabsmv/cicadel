package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
)

func (s *Server) devTools() []toolEntry {
	integer := func(desc string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 0, "description": desc}
	}
	tail := func(props map[string]any) map[string]any {
		props["since_seq"] = integer("Exclude entries at or before this sequence.")
		props["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "description": "Return the last N matching entries."}
		return props
	}
	tool := func(name, description string, props map[string]any) toolEntry {
		return toolEntry{
			def: ToolDefinition{Name: "cicadel_dev_" + name, Description: description, InputSchema: objectSchema(props, nil)},
			handler: func(ctx context.Context, raw json.RawMessage) (CallToolResult, *rpcError) {
				if name == "restart" && !s.allowMutate {
					return s.errorResult("cicadel_dev_restart is disabled in read-only mode. Start the MCP transport with --allow-mutate."), nil
				}
				q, err := devQuery(raw, props)
				if err != nil {
					return CallToolResult{}, &rpcError{Code: errCodeInvalidParams, Message: err.Error()}
				}
				return s.callDev(ctx, name, q), nil
			},
		}
	}
	return []toolEntry{
		tool("status", "Report dev server state, generations, child PID and retained error counts.", map[string]any{}),
		tool("wait_ready", "Wait for stable readiness or an immediate build or startup error.", map[string]any{
			"min_gen":     integer("Minimum ready generation. Use the previous ready_generation plus one after saving."),
			"timeout_sec": map[string]any{"type": "integer", "minimum": 1, "maximum": 3600, "description": "Wait timeout in seconds (default 15)."},
			"settle_ms":   map[string]any{"type": "integer", "minimum": 0, "maximum": 3600000, "description": "Milliseconds of uninterrupted readiness (default 0)."},
		}),
		tool("errors", "Read build, startup, runtime panic and browser errors.", tail(map[string]any{
			"kind": map[string]any{"type": "string", "enum": []string{"all", "build", "startup", "runtime", "browser"}},
		})),
		tool("logs", "Read secret-scrubbed application and build logs.", tail(map[string]any{
			"level":  stringProp("Log level, e.g. error."),
			"stream": map[string]any{"type": "string", "enum": []string{"app", "build"}},
		})),
		tool("requests", "Read recent proxied requests without query strings, headers or bodies.", tail(map[string]any{
			"status_min":  map[string]any{"type": "integer", "minimum": 0, "maximum": 599},
			"path_prefix": stringProp("Only paths beginning with this prefix."),
		})),
		tool("restart", "Queue a dev restart. Requires --allow-mutate.", map[string]any{
			"rebuild":       boolProp("Rebuild first (default true). Set false to reuse the ready binary."),
			"clear_buffers": boolProp("Clear diagnostic history before restarting (default false)."),
		}),
	}
}

// Only forward scalar arguments declared by this tool. The control plane
// validates filter values and ranges for both the CLI and MCP.
func devQuery(raw json.RawMessage, props map[string]any) (url.Values, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	q := url.Values{}
	for key, value := range args {
		prop, ok := props[key].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unknown argument %q", key)
		}
		text := string(value)
		invalid := fmt.Errorf("expected %s for %s", prop["type"], key)
		switch prop["type"] {
		case "string":
			if text == "null" || json.Unmarshal(value, &text) != nil {
				return nil, invalid
			}
		case "boolean":
			if text != "true" && text != "false" {
				return nil, invalid
			}
		case "integer":
			if _, err := strconv.ParseUint(text, 10, 64); err != nil {
				return nil, invalid
			}
		}
		q.Set(key, text)
	}
	return q, nil
}

func (s *Server) callDev(ctx context.Context, name string, q url.Values) CallToolResult {
	offline := func() CallToolResult {
		return CallToolResult{Content: []ToolContent{{Type: "text", Text: `{"running":false,"hint":"Run: go tool cicadel dev"}`}}}
	}
	method, timeout := http.MethodGet, 10*time.Second
	switch name {
	case "wait_ready":
		name = "status"
		seconds := 15
		if q.Has("timeout_sec") {
			n, err := strconv.Atoi(q.Get("timeout_sec"))
			if err != nil || n < 1 || n > 3600 {
				return s.errorResult("timeout_sec must be between 1 and 3600")
			}
			seconds = n
			q.Del("timeout_sec")
		}
		q.Set("wait", strconv.Itoa(seconds)+"s")
		timeout += time.Duration(seconds) * time.Second
	case "restart":
		method = http.MethodPost
	}
	d := s.devServer
	if d == nil {
		record, err := devcontrol.Discover(s.dir)
		if err != nil {
			return offline()
		}
		d = &record
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.Do(ctx, method, name, q)
	if err != nil {
		return offline()
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusBadRequest:
		return s.errorResult("invalid dev " + name + " parameters")
	case http.StatusConflict:
		return s.errorResult("dev restart unavailable: wait for readiness or request a rebuild")
	case http.StatusAccepted:
		if name == "restart" {
			return CallToolResult{Content: []ToolContent{{Type: "text", Text: `{"accepted":true}`}}}
		}
		return offline()
	case http.StatusOK:
	default:
		return offline()
	}
	const maxResponse = 16 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return offline()
	}
	if len(data) > maxResponse {
		return s.errorResult("dev response too large, use a smaller limit")
	}
	var result map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&result) != nil || result == nil || !json.Valid(data) {
		return offline()
	}
	clean := diagnostics.NewSecretScrubber(s.dir).WithValues(d.Token)
	data, err = json.Marshal(diagnostics.ScrubJSON(result, clean.Scrub))
	if err != nil {
		return s.errorResult("invalid dev response")
	}
	return CallToolResult{Content: []ToolContent{{Type: "text", Text: string(data)}}}
}
