package server

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
	"github.com/genguzzz/mediahub-oss/server-go/internal/ugc"
)

// Bilibili / YouTube (internal/ugc): video search, creators and their uploads, live rooms, a YouTube video's
// comments and captions. Same paths, parameters, caching and shapes as the Node server (server.ts "/v1/ugc/*").
func (s *S) registerUGC(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/ugc/search", j(s.ugcSearch))
	mux.HandleFunc("GET /v1/ugc/comments", j(s.ugcComments))
	mux.HandleFunc("GET /v1/ugc/transcript", j(s.ugcTranscript))
	mux.HandleFunc("GET /v1/ugc/creators", j(s.ugcCreators))
	mux.HandleFunc("GET /v1/ugc/live", j(s.ugcLive))
	mux.HandleFunc("GET /v1/ugc/uploads", j(s.ugcUploads))
}

var (
	ytVideoID = regexp.MustCompile(`^[\w-]{6,20}$`)
	ytLang    = regexp.MustCompile(`^[\w-]{2,10}$`)
	uidList   = regexp.MustCompile(`^\d+(,\d+){0,19}$`)
	creatorID = regexp.MustCompile(`^[\w-]{2,40}$`)
)

// detached: a cached upstream call outlives the request that started it (others may wait on the same key); each
// call has its own deadline.
func detached(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

// textParam reads a string parameter of min..max characters (min 0 = optional).
func textParam(q httpx.Q, k string, min, max int) (string, error) {
	v := q.Get(k)
	if n := runeLen(v); n < min || n > max {
		return "", httpx.BadRequest("")
	}
	return v, nil
}

// GET /v1/ugc/search?site&q&sort&filter → {items: Video[]}
func (s *S) ugcSearch(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	site, err := oneOf(q, "site", "", "bilibili", "youtube")
	if err != nil {
		return nil, err
	}
	text, err := textParam(q, "q", 1, 100)
	if err != nil {
		return nil, err
	}
	sort, err := oneOf(q, "sort", "relevance", "relevance", "latest", "views", "favorites", "danmaku")
	if err != nil {
		return nil, err
	}
	filter := q.Get("filter")
	if filter != "" {
		if filter, err = oneOf(q, "filter", "", "short", "medium", "long", "today", "week", "month"); err != nil {
			return nil, err
		}
	}
	items, err := cache.Remember(fmt.Sprintf("ugc:%s:%s:%s:%s", site, sort, filter, text), 10*time.Minute, func() ([]ugc.Video, error) {
		return s.UGC.SearchVideos(detached(r), site, text, sort, filter)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

// youtubeOnly: the comments / transcript routes take site=youtube (the default) only.
func youtubeOnly(q httpx.Q) error {
	_, err := oneOf(q, "site", "youtube", "youtube")
	return err
}

// GET /v1/ugc/comments?id&limit → {items: Comment[]}
func (s *S) ugcComments(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	if err := youtubeOnly(q); err != nil {
		return nil, err
	}
	id := q.Get("id")
	if !ytVideoID.MatchString(id) {
		return nil, httpx.BadRequest("")
	}
	limit, err := q.Int("limit", 30, 1, 100)
	if err != nil {
		return nil, err
	}
	items, err := cache.Remember(fmt.Sprintf("ugc:cm:%s:%d", id, limit), 30*time.Minute, func() ([]ugc.Comment, error) {
		return s.UGC.YouTubeComments(detached(r), id, limit)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

// GET /v1/ugc/transcript?id&lang&q&from&limit → {title, author, lengthSec, lang, langs, total, …searchCues}
func (s *S) ugcTranscript(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	if err := youtubeOnly(q); err != nil {
		return nil, err
	}
	id, lang := q.Get("id"), q.Str("lang", "zh")
	if !ytVideoID.MatchString(id) || !ytLang.MatchString(lang) {
		return nil, httpx.BadRequest("")
	}
	words, err := textParam(q, "q", 0, 200)
	if err != nil {
		return nil, err
	}
	from := 0.0
	if v := q.Get("from"); v != "" {
		if from, err = strconv.ParseFloat(v, 64); err != nil || from < 0 {
			return nil, httpx.BadRequest("")
		}
	}
	limit, err := q.Int("limit", 60, 1, 300)
	if err != nil {
		return nil, err
	}
	t, err := cache.Remember(fmt.Sprintf("ugc:tr:%s:%s", id, lang), 6*time.Hour, func() (*ugc.Transcript, error) {
		return s.UGC.YouTubeTranscript(detached(r), id, lang)
	})
	if err != nil {
		return nil, err
	}
	cues := make([]subsearch.Cue, len(t.Cues))
	for i, c := range t.Cues {
		cues[i] = subsearch.Cue{Start: c.Start, End: c.End, Text: c.Text}
	}
	out := subsearch.SearchCues(cues, words, from, limit, 1)
	out["title"], out["author"], out["lengthSec"], out["lang"], out["langs"] = t.Title, t.Author, t.LengthSec, t.Lang, t.Langs
	return out, nil
}

// GET /v1/ugc/creators?site&q → {items: Creator[]}
func (s *S) ugcCreators(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	site, err := oneOf(q, "site", "", "bilibili", "youtube")
	if err != nil {
		return nil, err
	}
	name, err := textParam(q, "q", 1, 60)
	if err != nil {
		return nil, err
	}
	items, err := cache.Remember(fmt.Sprintf("ugc:who:%s:%s", site, name), time.Hour, func() ([]ugc.Creator, error) {
		if site == "bilibili" {
			return s.UGC.BilibiliUsers(detached(r), name)
		}
		return s.UGC.YouTubeChannels(detached(r), name)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

// GET /v1/ugc/live?q&site → {items: LiveRoom[]}; ?uids=1,2,3 → {status: {uid: LiveRoom}} (Bilibili).
func (s *S) ugcLive(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	text, err := textParam(q, "q", 0, 60)
	if err != nil {
		return nil, err
	}
	uids := q.Get("uids")
	if uids != "" && !uidList.MatchString(uids) {
		return nil, httpx.BadRequest("")
	}
	site, err := oneOf(q, "site", "bilibili", "bilibili", "youtube")
	if err != nil {
		return nil, err
	}
	if uids != "" {
		st, err := s.UGC.BilibiliLiveStatus(detached(r), strings.Split(uids, ","))
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": st}, nil
	}
	if text == "" {
		return nil, httpx.Errf(400, "需要 q 或 uids")
	}
	items, err := cache.Remember(fmt.Sprintf("ugc:live:%s:%s", site, text), 2*time.Minute, func() ([]ugc.LiveRoom, error) {
		if site == "youtube" {
			return s.UGC.YouTubeLive(detached(r), text)
		}
		return s.UGC.BilibiliLiveSearch(detached(r), text)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

// GET /v1/ugc/uploads?site&id&name → {items: Video[]}. Bilibili needs the UP 主's name too (their uploads come
// from a search kept to their id).
func (s *S) ugcUploads(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	site, err := oneOf(q, "site", "", "bilibili", "youtube")
	if err != nil {
		return nil, err
	}
	id := q.Get("id")
	if !creatorID.MatchString(id) {
		return nil, httpx.BadRequest("")
	}
	name, err := textParam(q, "name", 0, 60)
	if err != nil {
		return nil, err
	}
	if site == "bilibili" && name == "" {
		return nil, httpx.Errf(400, "B站需要 UP 主名字（name）")
	}
	items, err := cache.Remember(fmt.Sprintf("ugc:up:%s:%s", site, id), 15*time.Minute, func() ([]ugc.Video, error) {
		if site == "bilibili" {
			return s.UGC.BilibiliUploads(detached(r), id, name)
		}
		return s.UGC.YouTubeUploads(detached(r), id)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}
