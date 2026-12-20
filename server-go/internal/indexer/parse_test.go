package indexer

import (
	"fmt"
	"testing"
)

func TestParseTitleEpisodes(t *testing.T) {
	for title, want := range map[string]string{
		"[Erai-raws] Hotel Inhumans Season 2 - 12 [1080p CR WEBRip HEVC AAC][MultiSub][935F102C]": "[12] S02 E12",
		"[SubsPlease] Show 2nd Season - 05 (1080p) [ABCD1234].mkv":                                "[5] S02 E05",
		"[LoliHouse] 杀手旅店 / HOTEL INHUMANS [01-13 合集][WebRip 1080p HEVC-10bit AAC][Fin]":          "[1 2 3 4 5 6 7 8 9 10 11 12 13] E01-E13",
		"HOTEL INHUMANS S02E10 1080p CR WEB-DL":                                                   "[10] S02 E10",
	} {
		m := ParseTitle(title)
		if got := fmt.Sprintf("%v %s", m.Episodes, m.SE); got != want {
			t.Errorf("%s: %q, want %q", title, got, want)
		}
	}
}
