// Package mcp serves an app's tools to agentd's CLI: an MCP endpoint over HTTP on loopback with one URL per turn,
// <base>/<turn token>. A token lives as long as its turn and maps to that turn's tools (closures over the turn's
// state). Stateless Streamable HTTP with JSON responses: initialize, tools/list, tools/call, ping.
package mcp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
)

// Tool is one tool: Handler gets the call's arguments and returns the text the model sees.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any // a JSON Schema object
	Handler     func(ctx context.Context, args json.RawMessage) (text string, isError bool)
}

// Server maps turn tokens to their tools. Mount Handler under Prefix (e.g. "/internal/mcp/").
type Server struct {
	Name   string // serverInfo name
	Prefix string // path prefix ending in "/"
	mu     sync.Mutex
	turns  map[string][]Tool
}

// Open registers a turn's tools; the returned token goes in the URL (Prefix + token). Close it after the turn.
func (s *Server) Open(tools []Tool) string {
	b := make([]byte, 24)
	rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	if s.turns == nil {
		s.turns = map[string][]Tool{}
	}
	s.turns[tok] = tools
	s.mu.Unlock()
	return tok
}

// Close retires a turn's token.
func (s *Server) Close(token string) {
	s.mu.Lock()
	delete(s.turns, token)
	s.mu.Unlock()
}

type rpc struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func loopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback() && r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("X-Real-IP") == ""
}

// ServeHTTP answers MCP requests for an open turn; anything else is 403/404/405.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !loopback(r) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}
	tok := strings.Trim(strings.TrimPrefix(r.URL.Path, s.Prefix), "/")
	s.mu.Lock()
	tools, ok := s.turns[tok]
	s.mu.Unlock()
	if !ok {
		http.Error(w, `{"error":"turn is over"}`, http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, `{"error":"stateless: POST only"}`, http.StatusMethodNotAllowed)
		return
	}
	var raw json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&raw); err != nil {
		writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error"}})
		return
	}
	if len(raw) > 0 && raw[0] == '[' {
		var batch []rpc
		json.Unmarshal(raw, &batch)
		var out []any
		for _, q := range batch {
			if a := s.answer(r.Context(), tools, q); a != nil {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, out)
		return
	}
	var q rpc
	json.Unmarshal(raw, &q)
	a := s.answer(r.Context(), tools, q)
	if a == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, a)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *Server) answer(ctx context.Context, tools []Tool, q rpc) any {
	if len(q.ID) == 0 { // a notification
		return nil
	}
	ok := func(result any) any { return map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result} }
	fail := func(code int, msg string) any {
		return map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": code, "message": msg}}
	}
	switch q.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(q.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = "2025-06-18"
		}
		name := s.Name
		if name == "" {
			name = "app"
		}
		return ok(map[string]any{"protocolVersion": p.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": name, "version": "1.0.0"}})
	case "ping":
		return ok(map[string]any{})
	case "tools/list":
		list := make([]any, 0, len(tools))
		for _, t := range tools {
			schema := t.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": schema})
		}
		return ok(map[string]any{"tools": list})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		json.Unmarshal(q.Params, &p)
		for _, t := range tools {
			if t.Name == p.Name {
				if len(p.Arguments) == 0 {
					p.Arguments = json.RawMessage("{}")
				}
				text, isErr := t.Handler(ctx, p.Arguments)
				return ok(map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isErr})
			}
		}
		return fail(-32602, "unknown tool "+p.Name)
	}
	return fail(-32601, "method not found: "+q.Method)
}
