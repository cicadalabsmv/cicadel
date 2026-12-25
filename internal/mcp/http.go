package mcp

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxHTTPBody = 1 << 20

// HTTPHandler implements stateless Streamable HTTP with JSON responses.
// The dev proxy authenticates requests and validates the peer, Host and Origin
// before calling this handler. There is no standalone GET event stream.
func (s *Server) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
			return
		}
		if !acceptsJSON(r.Header.Values("Accept")) {
			http.Error(w, "client must accept application/json", http.StatusNotAcceptable)
			return
		}
		const header = "Mcp-Protocol-Version"
		version := r.Header.Get(header)
		if len(r.Header.Values(header)) == 0 {
			version = "2025-03-26"
		}
		if len(r.Header.Values(header)) > 1 || (version != "2025-03-26" && version != "2025-06-18") {
			http.Error(w, "unsupported MCP protocol version", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHTTPBody))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "MCP request too large", http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil || !utf8.Valid(body) {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		resp := s.dispatch(r.Context(), body)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if init, ok := resp.Result.(initializeResult); ok {
			// The stdio fallback predates Streamable HTTP.
			if init.ProtocolVersion == DefaultProtocolVersion {
				init.ProtocolVersion = "2025-06-18"
				resp.Result = init
			}
			version = init.ProtocolVersion
		}
		w.Header().Set(header, version)
		w.Header().Set("Content-Type", "application/json")
		if e := resp.Error; e != nil && (e.Code == errCodeParseError || e.Code == errCodeInvalidRequest) {
			w.WriteHeader(http.StatusBadRequest)
		}
		json.NewEncoder(w).Encode(resp)
	})
}

func acceptsJSON(values []string) bool {
	if len(values) == 0 {
		return true
	}
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			media, params, err := mime.ParseMediaType(strings.TrimSpace(part))
			if err != nil || (media != "application/json" && media != "application/*" && media != "*/*") {
				continue
			}
			if q, ok := params["q"]; ok {
				weight, err := strconv.ParseFloat(q, 64)
				if err != nil || !(weight > 0 && weight <= 1) {
					continue
				}
			}
			return true
		}
	}
	return false
}
