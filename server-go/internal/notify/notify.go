// Package notify delivers progress notifications to the owner, as the Prowlarr115 plugin did through MoviePilot's
// message channel (a Telegram bot posting into a group): 入库完成, 等待刮削, NAS 缓冲, 失败, 可能认错, 待识别,
// 自动补字幕, AV / 里番, 批量入库汇总. Telegram is the only channel (NOTIFY_TELEGRAM_TOKEN + NOTIFY_TELEGRAM_CHAT);
// without them nothing is sent and every message is still a log line. Sending never blocks the caller: messages
// go through a small queue, a failed send is logged (no retry), and the token never appears in logs.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Notifier sends one message (title + text). The zero value and nil are valid and only log.
type Notifier struct {
	token, chat string
	api         string // https://api.telegram.org (tests point it at a fake)
	client      *http.Client
	q           chan msg
	once        sync.Once
	mu          sync.Mutex
	sent        []string // last titles, for tests and /admin
}

type msg struct{ title, text string }

// New: token + chat id (a group id like -100…, or @channel). proxy: optional http(s)/socks5 URL for api.telegram.org.
func New(token, chat, proxy string) *Notifier {
	n := &Notifier{token: strings.TrimSpace(token), chat: strings.TrimSpace(chat), api: "https://api.telegram.org"}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != "" {
		if u, err := url.Parse(proxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	n.client = &http.Client{Transport: tr, Timeout: 20 * time.Second}
	return n
}

// SetAPI points the notifier at another Bot API base (tests).
func (n *Notifier) SetAPI(base string) { n.api = strings.TrimRight(base, "/") }

// Configured: a channel is set.
func (n *Notifier) Configured() bool { return n != nil && n.token != "" && n.chat != "" }

// Send queues a message; it is always logged.
func (n *Notifier) Send(title, text string) {
	slog.Info("notify", "mod", "notify", "title", title, "text", cut(text, 300))
	if !n.Configured() {
		return
	}
	n.once.Do(func() {
		n.q = make(chan msg, 200)
		go n.loop()
	})
	select {
	case n.q <- msg{title, text}:
	default:
		slog.Warn("notify queue full, message dropped", "mod", "notify", "title", title)
	}
}

func (n *Notifier) loop() {
	for m := range n.q {
		if err := n.post(context.Background(), m); err != nil {
			slog.Warn("notify send failed", "mod", "notify", "title", m.title, "err", err)
		}
	}
}

func (n *Notifier) post(ctx context.Context, m msg) error {
	body := m.title
	if m.text != "" {
		body += "\n" + m.text
	}
	b, _ := json.Marshal(map[string]any{"chat_id": n.chat, "text": cut(body, 3900), "disable_web_page_preview": true})
	req, err := http.NewRequestWithContext(ctx, "POST", n.api+"/bot"+n.token+"/sendMessage", bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("request: %s", redact(err.Error(), n.token))
	}
	req.Header.Set("content-type", "application/json")
	res, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s", redact(err.Error(), n.token))
	}
	defer res.Body.Close()
	var out struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode != 200 || !out.OK {
		return fmt.Errorf("telegram HTTP %d: %s", res.StatusCode, out.Description)
	}
	n.mu.Lock()
	n.sent = append(n.sent, m.title)
	if len(n.sent) > 50 {
		n.sent = n.sent[len(n.sent)-50:]
	}
	n.mu.Unlock()
	return nil
}

// Check asks the Bot API who the bot is (系统状态 row); the token never appears in the error.
func (n *Notifier) Check(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, "GET", n.api+"/bot"+n.token+"/getMe", nil)
	if err != nil {
		return fmt.Errorf("request: %s", redact(err.Error(), n.token))
	}
	res, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s", redact(err.Error(), n.token))
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("telegram HTTP %d（检查 NOTIFY_TELEGRAM_TOKEN）", res.StatusCode)
	}
	return nil
}

// Sent: titles delivered recently (newest last).
func (n *Notifier) Sent() []string {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.sent...)
}

func redact(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "<token>")
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
