package subscribe

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/notify"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
)

// TMDb has one 36-episode season; release groups publish 「S1」「S2」 of 12. The subscription's search maps the
// S2 pack into the merged season (episodes 13-24, ep_offset 12) and the task carries that, so its strm land as
// S01E13-E24 in the merged season's folder.
func TestSubscriptionMergedSeason(t *testing.T) {
	m, w := newManager(t, AutoConfig{})
	ctx := context.Background()
	w.AddTV(651, "Merged Show", "Merged Show", day(-400), map[int]int{1: 36})
	w.AddRelease(testfake.Release{Title: "[Grp] Merged Show S1 [01-12][1080p HEVC]", Hash: hashOf(3), Size: 12e9})
	w.AddRelease(testfake.Release{Title: "[Grp] Merged Show S2 [01-12][1080p HEVC]", Hash: hashOf(4), Size: 12e9})
	one := 1
	out, err := m.create(ctx, 651, "tv", "Merged Show", "", &one, 1, "app", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SearchNow(ctx, out["id"].(int)); err != nil {
		t.Fatal(err)
	}
	tk := m.d.Pipe.Get(hashOf(4))
	if tk == nil {
		t.Fatalf("S2 pack not submitted; 115 tasks: %v", w.Offline)
	}
	if !strings.HasSuffix(tk.Dir, "/Season 1") || tk.Meta.IntOr("merged_season", 0) != 1 || tk.Meta.IntOr("ep_offset", 0) != 12 {
		t.Fatalf("task %s %v", tk.Dir, tk.Meta)
	}
	eps := tk.Meta.Ints("episodes")
	if len(eps) != 12 || eps[0] != 13 || eps[11] != 24 {
		t.Fatalf("episodes %v", eps)
	}
	s := m.Get(out["id"].(int))
	if !contains(s.Note, 13) || !contains(s.Note, 24) || contains(s.Note, 25) {
		t.Fatalf("note %v", s.Note)
	}
}

// The auto-subscribe run is reported to the owner; a skip already reported for the same reason is not repeated.
func TestAutoSubscribeNotification(t *testing.T) {
	m, w := newManager(t, AutoConfig{})
	n := notify.New(testfake.TelegramToken, "-1001", "")
	n.SetAPI(w.Telegram.URL)
	m.d.Pipe.SetNotifier(n)
	res := &AutoResult{Added: []map[string]any{{"name": "新番", "season": 1, "start": 1}},
		Skipped: []map[string]any{{"name": "长篇", "bangumiId": 7, "why": "这一季共 200 集"}, {"name": "旧的", "bangumiId": 8, "why": "订阅删除过（2026-01-01），不再自动加回来"}}}
	m.notifyAuto(res)
	m.notifyAuto(&AutoResult{Skipped: res.Skipped})
	deadline := time.Now().Add(3 * time.Second)
	for len(w.Messages()) < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	msgs := w.Messages()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "已订阅 新番 第 1 季") || !strings.Contains(msgs[0], "跳过 长篇：这一季共 200 集") || strings.Contains(msgs[0], "旧的") {
		t.Fatalf("messages %q", msgs)
	}
}
