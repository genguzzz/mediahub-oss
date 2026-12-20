package adult

import (
	"reflect"
	"testing"
)

func TestAVCode(t *testing.T) {
	for in, want := range map[string]string{
		"489155.com@DLDSS-537-U":         "DLDSS-537",
		"jur061":                         "JUR-061",
		"[FHD] EBWH-374 中文字幕.mp4":        "EBWH-374",
		"SSIS-12 1080P":                  "SSIS-012",
		"no code here":                   "",
		"Some.Movie.2023.1080p.x264.mkv": "",
	} {
		if got := AVCode(in); got != want {
			t.Errorf("AVCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseRelease(t *testing.T) {
	for in, want := range map[string][2]any{
		"[Maho.sub] 性活週間 THE ANIMATION - 02 [1080p]": {"性活週間", 2},
		"[240119][1][ピンクパイナップル] 勇者姫ミリア 第2話 [1080p]":  {"勇者姫ミリア", 2},
		"[KyokuSai] 勇者姫ミリア 第三話 [1080p]":              {"勇者姫ミリア", 1},
		"(同人誌) [サークル] なにか":                           {"", 0},
		"[Group] 何か VR180 版 - 01":                    {"", 0},
		"SSIS-123 中文字幕":                              {"", 0},
	} {
		s, ep := ParseRelease(in)
		if s != want[0] || ep != want[1] {
			t.Errorf("ParseRelease(%q) = %q, %d; want %v", in, s, ep, want)
		}
	}
}

func TestSeriesNamesAndVolumes(t *testing.T) {
	s, alts := SeriesNames("[AmateurSubs] Kyonyuu ga 2-nin Inaka ni Kita Tsuma 01-02 (English subs) [DVDRip 576p] (巨乳が2人いる田舎の妻 )")
	if s != "Kyonyuu ga 2-nin Inaka ni Kita Tsuma" || !reflect.DeepEqual(alts, []string{"巨乳が2人いる田舎の妻"}) {
		t.Errorf("SeriesNames → %q %q", s, alts)
	}
	if s, v := SplitVol("性活週間 THE ANIMATION 第2巻"); s != "性活週間 THE ANIMATION" || v != 2 {
		t.Errorf("SplitVol → %q %d", s, v)
	}
	if s, v := SplitVol("あの子 第十二話"); s != "あの子" || v != 12 {
		t.Errorf("SplitVol kanji → %q %d", s, v)
	}
	for in, want := range map[string]int{"[KyokuSai] 勇者姫ミリア 第三話.mkv": 3, "断れない母 後編.mp4": 2, "断れない母 前編.mp4": 1,
		"Show - 05 [1080p].mkv": 5, "Show #7.mp4": 7, "Show.mkv": 0} {
		if got := FileEp(in); got != want {
			t.Errorf("FileEp(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestScore(t *testing.T) {
	cases := []struct {
		q     string
		names []string
		min   float64
		max   float64
	}{
		{"勇者姫ミリア", []string{"勇者姫ミリア"}, 1, 1},
		{"性活週間", []string{"性活週間 THE ANIMATION"}, 0.9, 1},
		{"あの子", []string{"あの子2"}, 0, 0.5},       // a sequel
		{"大好きなママ", []string{"大小姐喜欢H"}, 0, 0.79}, // equal length is not "contains"
		{"淫獄團地", []string{"淫狱团地"}, 1, 1},        // Traditional = Simplified
	}
	for _, c := range cases {
		if got := Score(c.q, c.names); got < c.min || got > c.max {
			t.Errorf("Score(%q, %q) = %.2f, want %.2f..%.2f", c.q, c.names, got, c.min, c.max)
		}
	}
}

func TestRejected(t *testing.T) {
	if !Rejected("[Group] SSIS-123 something", false) || Rejected("SSIS-123", true) {
		t.Error("JAV check: 里番 rejects 番号 releases, AV does not")
	}
	if !Rejected("ロリ系", true) {
		t.Error("minors are rejected everywhere")
	}
}

// The Japanese name ends at its closing bracket (「… - English Softsubs」 after it kept Bangumi from matching).
func TestSeriesNamesJapaneseNameEndsAtItsBracket(t *testing.T) {
	s, alts := SeriesNames("[Emotion] Majime na Kimi ni Hamaru Karada The Animation (真面目なキミにハマるカラダ THE ANIMATION) - English Softsubs")
	if s != "Majime na Kimi ni Hamaru Karada The Animation" || !reflect.DeepEqual(alts, []string{"真面目なキミにハマるカラダ THE ANIMATION"}) {
		t.Errorf("SeriesNames → %q %q", s, alts)
	}
	if _, alts := SeriesNames("Akogare no Ano Hito to (憧れのあの女（ひと）と) [DVDRip]"); !reflect.DeepEqual(alts, []string{"憧れのあの女（ひと）と"}) {
		t.Errorf("nested → %q", alts)
	}
}

// A file name as the title (115 task name) parses like the release title.
func TestFileNameTitle(t *testing.T) {
	f := "[Emotion] Sare Tsuma wa Ubawaretai - 02 (DVD 720x480 h264 AC3) [B4B726C6].mkv"
	if s, ep := ParseRelease(f); s != "Sare Tsuma wa Ubawaretai" || ep != 2 {
		t.Errorf("ParseRelease → %q %d", s, ep)
	}
	if s, _ := SeriesNames(f); s != "Sare Tsuma wa Ubawaretai" {
		t.Errorf("SeriesNames → %q", s)
	}
}
