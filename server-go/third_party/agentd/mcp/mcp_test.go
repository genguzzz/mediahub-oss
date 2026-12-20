package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTurnEndpoint(t *testing.T) {
	s := &Server{Name: "bookhub", Prefix: "/internal/mcp/"}
	tok := s.Open([]Tool{{Name: "echo", Description: "d", Handler: func(ctx context.Context, a json.RawMessage) (string, bool) { return "got " + string(a), false }}})
	call := func(path, body string, hdr map[string]string) (*httptest.ResponseRecorder, map[string]any) {
		r := httptest.NewRequest("POST", path, bytes.NewBufferString(body))
		r.RemoteAddr = "127.0.0.1:5555"
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}
	_, init := call("/internal/mcp/"+tok, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, nil)
	if init["result"].(map[string]any)["protocolVersion"] != "2025-03-26" {
		t.Fatal(init)
	}
	if w, _ := call("/internal/mcp/"+tok, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil); w.Code != 202 {
		t.Fatal(w.Code)
	}
	_, list := call("/internal/mcp/"+tok, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	if len(list["result"].(map[string]any)["tools"].([]any)) != 1 {
		t.Fatal(list)
	}
	_, res := call("/internal/mcp/"+tok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"a":1}}}`, nil)
	if txt := res["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]; txt != `got {"a":1}` {
		t.Fatal(res)
	}
	if w, _ := call("/internal/mcp/"+tok, `{}`, map[string]string{"X-Forwarded-For": "1.2.3.4"}); w.Code != http.StatusForbidden {
		t.Fatal("proxied request accepted")
	}
	s.Close(tok)
	if w, _ := call("/internal/mcp/"+tok, `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`, nil); w.Code != 404 {
		t.Fatal("closed turn answered")
	}
}
