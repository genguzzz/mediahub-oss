// Package agentd is the Go client for agentd, the shared Claude Agent SDK runtime
// (https://github.com/genguzzz/agentd, README "Clients"): Query streams one turn's SDK messages, Steer adds a user
// message to a steerable turn, Health reads agentd's status. Package mcp serves an app's tools to agentd's CLI.
package agentd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to one agentd as one tenant.
type Client struct {
	URL   string // default http://127.0.0.1:8795
	Token string // the tenant token
	HTTP  *http.Client
}

// Error is an agentd failure; Status is the HTTP-ish code (429 = all slots busy).
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Request is the query options a tenant may send (README "API").
type Request struct {
	Prompt                 string               `json:"prompt"`
	Label                  string               `json:"label,omitempty"`
	Model                  string               `json:"model,omitempty"`
	SystemPrompt           any                  `json:"systemPrompt,omitempty"` // string or {"type":"custom","prompt":…}
	Tools                  []string             `json:"tools"`
	AllowedTools           []string             `json:"allowedTools,omitempty"`
	DisallowedTools        []string             `json:"disallowedTools,omitempty"`
	MCPServers             map[string]MCPServer `json:"mcpServers,omitempty"`
	MaxTurns               int                  `json:"maxTurns,omitempty"`
	Thinking               map[string]any       `json:"thinking,omitempty"`
	Effort                 string               `json:"effort,omitempty"`
	Resume                 string               `json:"resume,omitempty"`
	IncludePartialMessages bool                 `json:"includePartialMessages,omitempty"`
	OutputFormat           map[string]any       `json:"outputFormat,omitempty"`
	PersistSession         *bool                `json:"persistSession,omitempty"`
	Skills                 []string             `json:"skills,omitempty"`
	Steerable              bool                 `json:"steerable,omitempty"`
}

// MCPServer is an MCP endpoint over HTTP on this host (the only kind agentd accepts).
type MCPServer struct {
	Type    string            `json:"type"` // "http"
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// Message is one SDK message (SDKMessage of the TypeScript SDK) as JSON, with its type read out.
type Message struct {
	Type    string
	Subtype string
	Raw     json.RawMessage
}

// Health is agentd's status (never the credential).
type Health struct {
	OK         bool `json:"ok"`
	Credential struct {
		Set    bool   `json:"set"`
		Kind   string `json:"kind"`
		Length int    `json:"length"`
		Last4  string `json:"last4"`
		Error  string `json:"error"`
	} `json:"credential"`
	Proxy string `json:"proxy"`
	Queue struct {
		Running int `json:"running"`
		Waiting int `json:"waiting"`
		Max     int `json:"max"`
	} `json:"queue"`
}

// CredentialLabel is "订阅 …abcd" / "API key …abcd" / "".
func (h *Health) CredentialLabel() string {
	if h == nil || !h.Credential.Set {
		return ""
	}
	kind := "API key"
	if h.Credential.Kind == "oauth" {
		kind = "订阅"
	}
	return kind + " …" + h.Credential.Last4
}

func (c *Client) base() string {
	if c.URL == "" {
		return "http://127.0.0.1:8795"
	}
	return strings.TrimRight(c.URL, "/")
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Transport: &http.Transport{Proxy: nil}} // loopback: never through a proxy
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base()+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, &Error{Message: "agentd unreachable: " + err.Error()}
	}
	return resp, nil
}

func errorOf(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var e struct{ Error string }
	msg := strings.TrimSpace(string(b))
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	if resp.StatusCode != http.StatusTooManyRequests {
		msg = fmt.Sprintf("agentd %d: %s", resp.StatusCode, msg)
	}
	return &Error{Status: resp.StatusCode, Message: msg}
}

// Health reads agentd's status.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, "/v1/health", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errorOf(resp)
	}
	var h Health
	return &h, json.NewDecoder(resp.Body).Decode(&h)
}

// Stream is one running turn. Next returns the next SDK message, io.EOF at the end, or an *Error.
// Cancelling the context passed to Query (or Close) stops the turn in agentd too.
type Stream struct {
	TurnID string
	body   io.ReadCloser
	sc     *bufio.Scanner
	first  *Message
}

// Query starts a turn. The turn id (for Steer) is known when Query returns.
func (c *Client) Query(ctx context.Context, r Request) (*Stream, error) {
	if r.Tools == nil {
		r.Tools = []string{}
	}
	resp, err := c.do(ctx, http.MethodPost, "/v1/query", r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, errorOf(resp)
	}
	s := &Stream{body: resp.Body, sc: bufio.NewScanner(resp.Body)}
	s.sc.Buffer(make([]byte, 1<<20), 64<<20)
	m, err := s.read()
	if err != nil {
		s.Close()
		return nil, err
	}
	if m.Type == "agentd_turn" {
		var t struct{ ID string }
		json.Unmarshal(m.Raw, &t)
		s.TurnID = t.ID
	} else {
		s.first = m
	}
	return s, nil
}

func (s *Stream) read() (*Message, error) {
	for s.sc.Scan() {
		line := bytes.TrimSpace(s.sc.Bytes())
		if len(line) == 0 {
			continue
		}
		// Only type and subtype are common to every line: SDK messages carry other fields with their own types
		// ("status" is a string on system/status and task_notification), so agentd_error's fields are read only
		// for that line.
		var head struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
		}
		if err := json.Unmarshal(line, &head); err != nil {
			return nil, fmt.Errorf("agentd: bad line: %w", err)
		}
		switch head.Type {
		case "agentd_end":
			return nil, io.EOF
		case "agentd_error":
			var e struct {
				Status int    `json:"status"`
				Error  string `json:"error"`
			}
			if err := json.Unmarshal(line, &e); err != nil {
				return nil, fmt.Errorf("agentd: bad error line: %w", err)
			}
			msg := e.Error
			if e.Status != http.StatusTooManyRequests {
				msg = "agentd: " + msg
			}
			return nil, &Error{Status: e.Status, Message: msg}
		}
		return &Message{Type: head.Type, Subtype: head.Subtype, Raw: append(json.RawMessage(nil), line...)}, nil
	}
	if err := s.sc.Err(); err != nil {
		return nil, err
	}
	return nil, io.ErrUnexpectedEOF
}

// Next returns the next SDK message; io.EOF when the turn ended normally.
func (s *Stream) Next() (*Message, error) {
	if s.first != nil {
		m := s.first
		s.first = nil
		return m, nil
	}
	return s.read()
}

// Close stops reading (and the turn, if it is still running).
func (s *Stream) Close() error { return s.body.Close() }

// Steer adds a user message to a steerable turn; false once the turn stopped taking input.
func (c *Client) Steer(ctx context.Context, turnID, text string) (bool, error) {
	resp, err := c.do(ctx, http.MethodPost, "/v1/turns/"+turnID+"/input", map[string]string{"text": text})
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK, nil
}
