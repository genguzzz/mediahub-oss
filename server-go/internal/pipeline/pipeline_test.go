package pipeline

import "testing"

func TestEpOf(t *testing.T) {
	cases := []struct {
		name string
		s, e int
		ok   bool
	}{
		{"Show.S02E05.1080p.mkv", 2, 5, true},
		{"[DB]Koyomimonogatari_-_03_(10bit).mkv", -1, 3, true},
		{"[VCB-Studio] Show [12(24)][Ma10p_1080p].mkv", -1, 12, true},
		{"第07集.mp4", -1, 7, true},
		{"Brotherhood 64 END [BD 1080p].mkv", -1, 64, true},
		{"NCOP 01 [BD].mkv", 0, 0, false},
		{"movie.mkv", 0, 0, false},
	}
	for _, c := range cases {
		s, e, ok := epOf(c.name)
		if ok != c.ok || (ok && (s != c.s || e != c.e)) {
			t.Errorf("%s: got (%d,%d,%v) want (%d,%d,%v)", c.name, s, e, ok, c.s, c.e, c.ok)
		}
	}
}

func TestStepsAndLabel(t *testing.T) {
	tk := &Task{Status: "downloading", Added: 100, TS: map[string]int64{"submitted": 100}}
	stage, steps, failed := Steps(tk)
	if failed || stage != "115 离线下载中" || steps[2].State != "active" || steps[1].State != "done" {
		t.Fatalf("downloading: %s %+v", stage, steps)
	}
	tk = &Task{Status: "done", Emby: -5, Done: 200, TS: map[string]int64{}}
	_, steps, failed = Steps(tk)
	if !failed || steps[4].State != "error" {
		t.Fatalf("emby gave up: %+v", steps)
	}
	if l := Label("/115/Emby/动漫/无职转生 (2021) [tmdbid=94664]/Season 2"); l != "无职转生 (2021) 第2季" {
		t.Fatal(l)
	}
}
