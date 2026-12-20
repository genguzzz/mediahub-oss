// Package douban: Douban's "喜欢这部的人也喜欢" for a subject, from the mobile site API (m.douban.com/rexxar), which
// needs only a Referer. The Node server asked MoviePilot (/douban/recommend), which called Douban for it; this asks
// Douban directly. Goes out per egress (source `douban`).
package douban

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const ua = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148"

type Client struct {
	Base string // https://m.douban.com/rexxar/api/v2
}

func New() *Client { return &Client{Base: "https://m.douban.com/rexxar/api/v2"} }

// Rec is one recommended subject.
type Rec struct {
	ID     string
	Type   string // movie / tv
	Title  string
	Year   string
	Rating *float64 // nil when Douban shows no score
	Poster string   // Douban poster URL ("" when none)
}

var yearRx = regexp.MustCompile(`^(\d{4})`)

// Related: the subjects Douban recommends for subject id (kind movie or tv), in Douban's order.
func (c *Client) Related(ctx context.Context, id, kind string) ([]Rec, error) {
	req, err := http.NewRequest("GET", fmt.Sprintf("%s/%s/%s/recommendations?count=15", c.Base, kind, id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("user-agent", ua)
	req.Header.Set("referer", "https://m.douban.com/")
	var list []struct {
		ID           string `json:"id"`
		Type         string `json:"type"`
		Title        string `json:"title"`
		Year         string `json:"year"`
		CardSubtitle string `json:"card_subtitle"` // "1994 / 美国 / 剧情 …"
		Rating       *struct {
			Value float64 `json:"value"`
		} `json:"rating"`
		Pic struct {
			Large  string `json:"large"`
			Normal string `json:"normal"`
		} `json:"pic"`
	}
	if err := httpx.Do(ctx, egress.Client(egress.Douban, true), req, 40*time.Second, &list); err != nil {
		var ue *httpx.UpstreamError
		if errors.As(err, &ue) && ue.Status == 404 {
			return nil, httpx.Errf(404, "豆瓣上没有这个条目")
		}
		return nil, &httpx.UpstreamError{Status: 502, Msg: "豆瓣相关推荐读取失败：" + err.Error()}
	}
	out := make([]Rec, 0, len(list))
	for _, x := range list {
		if x.ID == "" || x.Title == "" {
			continue
		}
		r := Rec{ID: x.ID, Type: x.Type, Title: x.Title, Year: x.Year, Poster: x.Pic.Large}
		if r.Type != "movie" && r.Type != "tv" {
			r.Type = kind
		}
		if r.Year == "" {
			if m := yearRx.FindStringSubmatch(x.CardSubtitle); m != nil {
				r.Year = m[1]
			}
		}
		if r.Poster == "" {
			r.Poster = x.Pic.Normal
		}
		if x.Rating != nil && x.Rating.Value > 0 {
			v := x.Rating.Value
			r.Rating = &v
		}
		out = append(out, r)
	}
	return out, nil
}
