package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/cicadalabsmv/cicadel/internal/devbrowser"
	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
)

func (s *Server) browserTools() []toolEntry {
	var entries []toolEntry
	for _, op := range []struct{ name, kind, desc string }{
		{"screenshot", "screenshot", "Capture inline PNG and correlated diagnostics for a local path."},
		{"dom_snapshot", "snapshot", "Read a compact accessibility tree and page diagnostics."},
		{"browser_check", "check", "Audit local paths at one or more comma-separated viewports."},
		{"interact", "interact", "Run up to 20 browser actions, including form submissions. Requires --allow-mutate."},
	} {
		props := map[string]any{
			"viewport":       stringProp("desktop, tablet, mobile or WxH"),
			"dpr":            map[string]any{"type": "number", "minimum": 0.5, "maximum": 3},
			"color_scheme":   map[string]any{"type": "string", "enum": []string{"light", "dark"}},
			"as":             stringProp("dev-session account email (requires local dev auth)"),
			"allow_external": boolProp("Allow public external resources"),
			"wait_selector":  stringProp("CSS selector to wait for before capture"),
		}
		required := []string{"path"}
		if op.kind == "check" {
			props["paths"] = map[string]any{"type": "array", "items": stringProp("Absolute local path"), "minItems": 1, "maxItems": 32}
			required = []string{"paths"}
		} else {
			props["path"] = stringProp("Absolute local path, such as /admin/")
			props["selector"] = stringProp("Scope screenshot or accessibility tree to this CSS selector")
		}
		if op.kind == "screenshot" || op.kind == "interact" {
			props["full_page"] = boolProp("Capture entire document")
		}
		if op.kind == "interact" {
			required = append(required, "steps")
			props["screenshot"] = boolProp("Include final PNG")
			props["steps"] = map[string]any{"type": "array", "minItems": 1, "maxItems": 20, "items": objectSchema(map[string]any{
				"action":   map[string]any{"type": "string", "enum": []string{"navigate", "click", "fill", "select", "submit", "wait_selector", "wait_idle"}},
				"path":     stringProp("Local path for navigate"),
				"selector": stringProp("CSS selector"),
				"value":    stringProp("Text or option value"),
			}, []string{"action"})}
		}
		entries = append(entries, toolEntry{
			def:     ToolDefinition{Name: "cicadel_dev_" + op.name, Description: op.desc, InputSchema: objectSchema(props, required)},
			handler: s.browserHandler(op.kind, props),
		})
	}
	return entries
}

func (s *Server) browserHandler(kind string, props map[string]any) toolHandler {
	return func(ctx context.Context, raw json.RawMessage) (CallToolResult, *rpcError) {
		if kind == "interact" && !s.allowMutate {
			return s.errorResult("interact requires --allow-mutate"), nil
		}
		var req devbrowser.Request
		var fields map[string]json.RawMessage
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		err := dec.Decode(&req)
		if err == nil {
			err = json.Unmarshal(raw, &fields)
		}
		for k := range fields {
			if _, ok := props[k]; !ok {
				err = errors.New("unknown browser argument")
			}
		}
		if err == nil {
			err = req.Validate(kind)
		}
		if err != nil {
			return CallToolResult{}, &rpcError{Code: errCodeInvalidParams, Message: err.Error()}
		}
		d := s.devServer
		if d == nil {
			record, e := devcontrol.Discover(s.dir)
			if e != nil {
				return s.errorResult("start cicadel dev first"), nil
			}
			d = &record
		}
		result, err := d.Browser(ctx, kind, req)
		if err != nil {
			return s.errorResult(diagnostics.NewSecretScrubber(s.dir).WithValues(d.Token).Scrub(err.Error())), nil
		}
		var blocks []ToolContent
		if len(result.PNG) > 0 {
			blocks = append(blocks, ToolContent{Type: "image", Data: base64.StdEncoding.EncodeToString(result.PNG), MimeType: "image/png"})
		}
		data, err := json.Marshal(result.Diagnostics(kind))
		if err != nil {
			return s.errorResult("invalid browser result"), nil
		}
		if d.Token != "" {
			data = bytes.ReplaceAll(data, []byte(d.Token), []byte("[redacted]"))
		}
		blocks = append(blocks, ToolContent{Type: "text", Text: string(data)})
		return CallToolResult{Content: blocks}, nil
	}
}
