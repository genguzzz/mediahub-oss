package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
)

func TestSendAndCheck(t *testing.T) {
	w := testfake.New()
	defer w.Close()
	n := New(testfake.TelegramToken, "-1009", "")
	n.SetAPI(w.Telegram.URL)
	if err := n.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	n.Send("✅ 标题", "正文")
	deadline := time.Now().Add(3 * time.Second)
	for len(w.Messages()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m := w.Messages(); len(m) != 1 || m[0] != "✅ 标题\n正文" || w.Sent[0].Chat != "-1009" {
		t.Fatalf("sent %v", w.Sent)
	}
	if s := n.Sent(); len(s) != 1 || s[0] != "✅ 标题" {
		t.Fatalf("Sent() %v", s)
	}
}

// A wrong token fails without showing it; nil and unconfigured notifiers only log.
func TestErrorsAndOff(t *testing.T) {
	w := testfake.New()
	defer w.Close()
	n := New("999:secret-token", "-1", "")
	n.SetAPI(w.Telegram.URL)
	err := n.Check(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("check: %v", err)
	}
	if err := n.post(context.Background(), msg{"t", "x"}); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("post: %v", err)
	}
	var none *Notifier
	none.Send("x", "y")
	New("", "", "").Send("x", "y")
	if none.Configured() || New("tok", "", "").Configured() || none.Sent() != nil {
		t.Fatal("configured without token + chat")
	}
	if e := redact("dial https://api/bot123:abc/sendMessage", "123:abc"); strings.Contains(e, "123:abc") {
		t.Fatal(e)
	}
}
