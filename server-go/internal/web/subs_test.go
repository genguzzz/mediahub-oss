package web

import (
	"bytes"
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
)

// A stand-in ffmpeg: writes a font for every -dump_attachment, checks the track it was asked for, and prints
// an ASS file with three events wherever it starts (the job keeps each line once).
const fakeFFmpeg = `#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    -dump_attachment*) printf 'FONT' > "$2"; shift ;;
    -map) [ "$2" = "0:s:1" ] || { echo "wrong track $2" >&2; exit 1; }; shift ;;
  esac
  shift
done
printf '[Script Info]\nScriptType: v4.00+\n\n[V4+ Styles]\nFormat: Name, Fontname\nStyle: Default,X\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n'
printf 'Dialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,one\n'
printf 'Dialogue: 0,0:01:40.00,0:01:42.00,Default,,0,0,0,,two\n'
printf 'Dialogue: 0,0:10:00.50,0:10:02.00,Default,,0,0,0,,three\n'
`

func TestEmbeddedSubtitleStream(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(fakeFFmpeg), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	// Emby: one film with two embedded subtitle tracks (Index 3, 4) and two fonts
	em := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/Items") || r.URL.Query().Get("Ids") != "42" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"Items":[{"Id":"42","MediaSources":[{"Id":"ms1","MediaStreams":[
			{"Index":0,"Type":"Video","Codec":"hevc"},{"Index":1,"Type":"Audio","Codec":"flac"},
			{"Index":2,"Type":"Subtitle","Codec":"srt","IsExternal":true},
			{"Index":3,"Type":"Subtitle","Codec":"ass"},{"Index":4,"Type":"Subtitle","Codec":"ass"},
			{"Index":5,"Type":"Attachment","Codec":"ttf"},{"Index":6,"Type":"Attachment","Codec":"ttf"}]}]}]}`)
	}))
	defer em.Close()
	// the "CDN": a file with Range support
	blob := bytes.Repeat([]byte("x"), 1<<20)
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.mkv", time.Time{}, bytes.NewReader(blob))
	}))
	defer cdn.Close()

	cache := t.TempDir()
	mux := http.NewServeMux()
	registerRemux(mux, &config.Config{CacheDir: cache}, emby.New(em.URL, "k", "", "", ""),
		func(context.Context, string, string, string) (string, int64, error) {
			return cdn.URL + "/f.mkv", 0, nil
		})

	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec.Code, rec.Body.String()
	}
	// the second embedded track is 0:s:1 for ffmpeg; the stream ends once the whole track is read
	code, body := get("/v1/remux/sub/42?source=ms1&index=4&t=300")
	if code != 200 {
		t.Fatalf("stream: %d %s", code, body)
	}
	if !strings.HasPrefix(body, "[Script Info]") || strings.Count(body, "Dialogue:") != 3 || strings.Contains(body, "; error") {
		t.Fatalf("stream body:\n%s", body)
	}
	// kept on disk, events by time, and answered from there next time
	saved, err := os.ReadFile(filepath.Join(cache, "subs", "42_ms1_4.ass"))
	if err != nil {
		t.Fatal(err)
	}
	if i1, i3 := strings.Index(string(saved), ",one"), strings.Index(string(saved), ",three"); i1 < 0 || i3 < i1 {
		t.Fatalf("saved file:\n%s", saved)
	}
	if code, again := get("/v1/remux/sub/42?source=ms1&index=4&t=0"); code != 200 || strings.Count(again, "Dialogue:") != 3 {
		t.Fatalf("from disk: %d\n%s", code, again)
	}
	// fonts from the first read
	if code, f := get("/v1/remux/sub/42/font/1?source=ms1"); code != 200 || f != "FONT" {
		t.Fatalf("font: %d %q", code, f)
	}
	if code, _ := get("/v1/remux/sub/42/font/9?source=ms1"); code != 404 {
		t.Fatalf("missing font: %d", code)
	}
	// an external or unknown track is not extracted
	for _, p := range []string{"/v1/remux/sub/42?source=ms1&index=2", "/v1/remux/sub/42?source=ms1&index=9", "/v1/remux/sub/42?source=zz&index=3"} {
		if code, _ := get(p); code != 404 {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
	// a seek report for a track that is not being read is harmless
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/remux/sub/42/at?source=ms1&index=3&t=10", nil))
	if rec.Code != 200 {
		t.Fatalf("at: %d", rec.Code)
	}
}

func TestSubtitleGaps(t *testing.T) {
	inf := math.Inf(1)
	var c []span
	if a, b, ok := nextGap(c, 290); !ok || a != 290 || !math.IsInf(b, 1) {
		t.Fatalf("empty: %v %v %v", a, b, ok)
	}
	c = addCover(c, 290, inf) // read from 290 to the end: next is the start, up to 290
	if a, b, ok := nextGap(c, 290); !ok || a != 0 || b != 290 {
		t.Fatalf("after the end: %v %v %v", a, b, ok)
	}
	c = addCover(c, 0, 120) // stopped at 120 (a seek): from 120 up to 290
	if a, b, ok := nextGap(c, 50); !ok || a != 120 || b != 290 {
		t.Fatalf("middle: %v %v %v", a, b, ok)
	}
	c = addCover(c, 120, 290)
	if len(c) != 1 || c[0].a != 0 || !math.IsInf(c[0].b, 1) {
		t.Fatalf("merged: %v", c)
	}
	if _, _, ok := nextGap(c, 0); ok {
		t.Fatal("complete track still has a gap")
	}
	if !covered(c, 1000) || covered([]span{{10, 20}}, 25) {
		t.Fatal("covered")
	}
}

func TestDialogueStart(t *testing.T) {
	if s, ok := dialogueStart("Dialogue: 1,0:49:51.93,0:49:54.14,Dial-CN,,0,0,0,,我"); !ok || math.Abs(s-2991.93) > 1e-6 {
		t.Fatalf("got %v %v", s, ok)
	}
	if _, ok := dialogueStart("Comment: 0,0:00:01.00,…"); ok {
		t.Fatal("comment taken as dialogue")
	}
	head, body, ok := cutEvents("[Script Info]\n\n[Events]\nFormat: Layer, Start\nDialogue: 0,0:00:01.00,x\n")
	if !ok || !strings.HasSuffix(head, "Format: Layer, Start\n") || body != "Dialogue: 0,0:00:01.00,x\n" {
		t.Fatalf("cutEvents: %q %q", head, body)
	}
}
