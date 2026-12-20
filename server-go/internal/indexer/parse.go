package indexer

import (
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// Meta is what a release title says about itself (MoviePilot's MetaInfo fields the app shows).
type Meta struct {
	Group    string
	Res      string
	Codec    string
	Type     string // BluRay / WEB-DL / …
	Effect   string // HDR / DV
	Season   *int
	Episodes []int
	SE       string // "S01 E01-E12"
}

var (
	groupRx   = regexp.MustCompile(`^\s*[\[【]([^\]】]{1,40})[\]】]`)
	groupTail = regexp.MustCompile(`-([A-Za-z0-9@.]{2,20})(?:\.[a-z0-9]{2,4})?\s*$`)
)

// ParseTitle extracts group, resolution, codec, season and episodes from a release name.
func ParseTitle(t string) Meta {
	var m Meta
	if g := groupRx.FindStringSubmatch(t); g != nil {
		m.Group = strings.TrimSpace(g[1])
	} else if g := groupTail.FindStringSubmatch(t); g != nil && !regexp.MustCompile(`(?i)^(dl|rip|\d+p)$`).MatchString(g[1]) {
		m.Group = g[1]
	}
	switch {
	case policy.Match(`(?i)2160p|\b4k\b|uhd`, t):
		m.Res = "2160p"
	case policy.Match(`(?i)1080[pi]`, t):
		m.Res = "1080p"
	case policy.Match(`(?i)720p`, t):
		m.Res = "720p"
	}
	switch {
	case policy.Match(`(?i)hevc|x265|h\.?265`, t):
		m.Codec = "H265"
	case policy.Match(`(?i)\bav1\b`, t):
		m.Codec = "AV1"
	case policy.Match(`(?i)\bavc\b|x264|h\.?264`, t):
		m.Codec = "H264"
	}
	switch {
	case policy.Match(`(?i)remux`, t):
		m.Type = "Remux"
	case policy.Match(`(?i)blu-?ray|\bbd(rip)?\b|\bbd\b`, t):
		m.Type = "BluRay"
	case policy.Match(`(?i)web-?dl`, t):
		m.Type = "WEB-DL"
	case policy.Match(`(?i)webrip`, t):
		m.Type = "WEBRip"
	case policy.Match(`(?i)hdtv`, t):
		m.Type = "HDTV"
	}
	switch {
	case policy.Match(`(?i)dolby ?vision|\bdv\b|\bdovi\b`, t):
		m.Effect = "DV"
	case policy.Match(`(?i)\bhdr(10\+?)?\b`, t):
		m.Effect = "HDR"
	}
	if ss := policy.TitleSeasons(t); len(ss) > 0 {
		s := ss[0]
		m.Season = &s
	} else if se := policy.Find(`(?i)\bS(\d{1,2})\s*E\d`, t); se != nil {
		s, _ := strconv.Atoi(se[1])
		m.Season = &s
	}
	m.Episodes = parseEpisodes(t)
	var parts []string
	if m.Season != nil {
		parts = append(parts, fmt.Sprintf("S%02d", *m.Season))
	}
	if n := len(m.Episodes); n == 1 {
		parts = append(parts, fmt.Sprintf("E%02d", m.Episodes[0]))
	} else if n > 1 {
		parts = append(parts, fmt.Sprintf("E%02d-E%02d", m.Episodes[0], m.Episodes[n-1]))
	}
	m.SE = strings.Join(parts, " ")
	return m
}

// parseEpisodes: S01E05, E05-E12, 第5集, [05], - 05, ranges 01-12.
func parseEpisodes(t string) []int {
	rangeOf := func(a, b string) []int {
		x, _ := strconv.Atoi(a)
		y, _ := strconv.Atoi(b)
		if x <= 0 || y < x || y-x > 2000 || (x >= 1900 && x <= 2100) {
			return nil
		}
		out := make([]int, 0, y-x+1)
		for e := x; e <= y; e++ {
			out = append(out, e)
		}
		return out
	}
	if m := policy.Find(`(?i)\bS\d{1,2}\s*E(\d{1,4})\s*-\s*(?:S\d{1,2})?E?(\d{1,4})\b`, t); m != nil {
		if r := rangeOf(m[1], m[2]); r != nil {
			return r
		}
	}
	if m := policy.Find(`(?i)\bS\d{1,2}\s*E(\d{1,4})\b`, t); m != nil {
		n, _ := strconv.Atoi(m[1])
		return []int{n}
	}
	// the season number is not an episode: 「Hotel Inhumans Season 2 - 12」 is episode 12, not 2-12
	t = policy.Replace(`(?i)\bseason\s*\d{1,2}\b|\b\d{1,2}(?:st|nd|rd|th)\s+season\b`, t, "Season")
	if m := policy.Find(`(?i)\bE[Pp]?(\d{1,4})\s*-\s*E?[Pp]?(\d{1,4})\b`, t); m != nil {
		if r := rangeOf(m[1], m[2]); r != nil {
			return r
		}
	}
	if m := policy.Find(`第\s*(\d{1,4})\s*[-~～]\s*(\d{1,4})\s*[集话話]`, t); m != nil {
		if r := rangeOf(m[1], m[2]); r != nil {
			return r
		}
	}
	if m := policy.Find(`第\s*(\d{1,4})\s*[集话話]`, t); m != nil {
		n, _ := strconv.Atoi(m[1])
		return []int{n}
	}
	if m := policy.Find(`[\[【\s(](\d{1,3})\s*[-~～]\s*(\d{1,3})(?=\s*(?:合集|话|話|集|fin|end|\]|】|\)|\s|$))`, t); m != nil {
		if r := rangeOf(m[1], m[2]); r != nil {
			return r
		}
	}
	if m := policy.Find(`\s-\s(\d{1,3})(?:v\d)?(?=\s|\[|\(|\.|$)`, t); m != nil {
		n, _ := strconv.Atoi(m[1])
		return []int{n}
	}
	if m := policy.Find(`[\[【](\d{1,3})(?:v\d)?[\]】]`, t); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n > 0 && !(n == 720 || n == 1080) {
			return []int{n}
		}
	}
	if m := policy.Find(`(?i)\bE[Pp]?(\d{1,4})\b`, t); m != nil {
		n, _ := strconv.Atoi(m[1])
		return []int{n}
	}
	return nil
}

var btihRx = regexp.MustCompile(`(?i)xt=urn:btih:([0-9a-z]+)`)

// Btih returns the info hash of a magnet (hex lower case; base32 converted). "" when none.
func Btih(link string) string {
	m := btihRx.FindStringSubmatch(link)
	if m == nil {
		return ""
	}
	h := m[1]
	if len(h) == 32 {
		b, err := base32.StdEncoding.DecodeString(strings.ToUpper(h))
		if err != nil {
			return ""
		}
		h = hex.EncodeToString(b)
	}
	if len(h) != 40 {
		return ""
	}
	return strings.ToLower(h)
}

var trRx = regexp.MustCompile(`[&?](tr=[^&]+)`)

// HexMagnet normalises the hash to 40-hex, keeps the trackers and sets dn.
func HexMagnet(magnet, title string) string {
	h := Btih(magnet)
	if h == "" {
		return magnet
	}
	out := "magnet:?xt=urn:btih:" + h + "&dn=" + url.QueryEscape(title)
	for _, t := range trRx.FindAllStringSubmatch(magnet, -1) {
		out += "&" + t[1]
	}
	return out
}

var PublicTrackers = []string{"http://nyaa.tracker.wf:7777/announce", "udp://tracker.opentrackr.org:1337/announce",
	"udp://open.stealth.si:80/announce", "udp://tracker.torrent.eu.org:451/announce", "udp://exodus.desync.com:6969/announce"}

// WithTrackers adds public trackers to a magnet without any (115 and qB get torrent info much faster).
func WithTrackers(u string) string {
	if !strings.HasPrefix(u, "magnet:") || strings.Contains(u, "tr=") {
		return u
	}
	for _, t := range PublicTrackers {
		u += "&tr=" + url.QueryEscape(t)
	}
	return u
}
