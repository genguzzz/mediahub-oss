// Package douban: Douban lists from the mobile site API (m.douban.com/rexxar), which needs only a Referer:
// "喜欢这部的人也喜欢" for a subject, and the 发现 rankings (Top250, weekly lists, hot, showing, high-score).
// The Node server asked MoviePilot (/douban/recommend, /recommend/douban_*), which called Douban for them; this
// asks Douban directly. Goes out per egress (source `douban`).
package douban

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const ua = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148"

type Client struct {
	Base string // https://m.douban.com/rexxar/api/v2
}

func New() *Client { return &Client{Base: "https://m.douban.com/rexxar/api/v2"} }

// Rec is one Douban subject (film or show).
type Rec struct {
	ID            string
	Type          string // movie / tv
	Title         string
	OriginalTitle string
	Year          string
	Overview      string
	Rating        *float64 // nil when Douban shows no score
	Poster        string   // Douban poster URL ("" when none)
}

// subject is the fields every rexxar list item has (in one of several layouts).
type subject struct {
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	Title         string          `json:"title"`
	OriginalTitle string          `json:"original_title"`
	Year          string          `json:"year"`
	CardSubtitle  string          `json:"card_subtitle"` // "1994 / 美国 / 剧情 …"
	Description   string          `json:"description"`
	Comment       json.RawMessage `json:"comment"` // a text on collections, an object on /recommend
	CoverURL      string          `json:"cover_url"`
	Cover         *struct {
		URL string `json:"url"`
	} `json:"cover"`
	Pic *struct {
		Large  string `json:"large"`
		Normal string `json:"normal"`
	} `json:"pic"`
	Rating *struct {
		Value float64 `json:"value"`
	} `json:"rating"`
}

var yearRx = regexp.MustCompile(`^(\d{4})`)

// rec maps a list item; ok=false for what is not a film or show (books, games, empty rows).
func (x subject) rec() (Rec, bool) {
	if x.ID == "" || x.Title == "" || x.Type != "movie" && x.Type != "tv" {
		return Rec{}, false
	}
	r := Rec{ID: x.ID, Type: x.Type, Title: x.Title, OriginalTitle: x.OriginalTitle, Year: x.Year, Overview: x.Description}
	if r.Year == "" {
		if m := yearRx.FindStringSubmatch(x.CardSubtitle); m != nil {
			r.Year = m[1]
		}
	}
	if r.Overview == "" {
		var s string
		if json.Unmarshal(x.Comment, &s) == nil {
			r.Overview = strings.TrimSpace(s)
		}
	}
	switch {
	case x.CoverURL != "":
		r.Poster = x.CoverURL
	case x.Pic != nil && x.Pic.Large != "":
		r.Poster = x.Pic.Large
	case x.Pic != nil:
		r.Poster = x.Pic.Normal
	case x.Cover != nil:
		r.Poster = x.Cover.URL
	}
	if x.Rating != nil && x.Rating.Value > 0 {
		v := x.Rating.Value
		r.Rating = &v
	}
	return r, true
}

func (c *Client) get(ctx context.Context, path string, q url.Values, what string, out any) error {
	u := c.Base + "/" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("user-agent", ua)
	req.Header.Set("referer", "https://m.douban.com/")
	if err := httpx.Do(ctx, egress.Client(egress.Douban, true), req, 40*time.Second, out); err != nil {
		var ue *httpx.UpstreamError
		if errors.As(err, &ue) && ue.Status == 404 {
			return httpx.Errf(404, "豆瓣上没有这个条目")
		}
		return &httpx.UpstreamError{Status: 502, Msg: what + "读取失败：" + err.Error()}
	}
	return nil
}

func recs(list []subject) []Rec {
	out := make([]Rec, 0, len(list))
	for _, x := range list {
		if r, ok := x.rec(); ok {
			out = append(out, r)
		}
	}
	return out
}

// Related: the subjects Douban recommends for subject id (kind movie or tv), in Douban's order.
func (c *Client) Related(ctx context.Context, id, kind string) ([]Rec, error) {
	var list []subject
	if err := c.get(ctx, kind+"/"+id+"/recommendations", url.Values{"count": {"15"}}, "豆瓣相关推荐", &list); err != nil {
		return nil, err
	}
	out := recs(list)
	return out[:min(15, len(out))], nil
}

// List reads one page of a list: a subject collection ("subject_collection/movie_top250/items") or a
// recommendation query ("movie/recommend" with sort=…), start / count as Douban pages them.
func (c *Client) List(ctx context.Context, path string, q url.Values, start, count int) ([]Rec, error) {
	v := url.Values{}
	for k, x := range q {
		v[k] = x
	}
	v.Set("start", strconv.Itoa(start))
	v.Set("count", strconv.Itoa(count))
	var d struct {
		Collection []subject `json:"subject_collection_items"`
		Items      []subject `json:"items"`
	}
	if err := c.get(ctx, path, v, "豆瓣榜单", &d); err != nil {
		return nil, err
	}
	return recs(append(d.Collection, d.Items...)), nil
}
