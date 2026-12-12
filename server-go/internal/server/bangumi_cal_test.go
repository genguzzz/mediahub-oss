package server

import (
	"errors"
	"testing"
	"time"
)

// A stale calendar is served at once and refreshed in the background; a failed refresh keeps the old one.
func TestBangumiCalendarKeepsLastGood(t *testing.T) {
	old := fetchBangumiCalendar
	defer func() { fetchBangumiCalendar = old }()
	done := make(chan struct{}, 1)
	fetchBangumiCalendar = func() ([]bgmDay, error) { done <- struct{}{}; return nil, errors.New("api.bgm.tv 返回 502") }
	bgmCal.Lock()
	bgmCal.days, bgmCal.at, bgmCal.refreshing = []bgmDay{{}}, time.Now().Add(-7*time.Hour), false
	bgmCal.Unlock()

	days, err := bangumiDays()
	if err != nil || len(days) != 1 {
		t.Fatalf("stale calendar not served: %v %v", days, err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("no background refresh")
	}
	time.Sleep(50 * time.Millisecond)
	bgmCal.Lock()
	defer bgmCal.Unlock()
	if len(bgmCal.days) != 1 || bgmCal.refreshing {
		t.Fatalf("failed refresh should keep the old calendar (days %d, refreshing %v)", len(bgmCal.days), bgmCal.refreshing)
	}
}
