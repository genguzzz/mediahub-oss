package server

import (
	"log/slog"
	"net/http"
	"sync"

	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// Library rows carry their own artwork. Never return file paths or playback URLs here.
type homeTitle struct {
	embyBriefT
	Backdrop *imgRef  `json:"backdrop,omitempty"`
	Overview string   `json:"overview,omitempty"`
	Genres   []string `json:"genres,omitempty"`
	Rating   *float64 `json:"rating,omitempty"`
	Minutes  int64    `json:"minutes,omitempty"`
	Progress float64  `json:"progress,omitempty"`
}
type homeRow struct {
	ID    string      `json:"id"`
	Name  string      `json:"name"`
	Items []homeTitle `json:"items"`
	Error string      `json:"error,omitempty"`
}
type home struct {
	Libraries []homeRow `json:"libraries"`
	Next      homeRow   `json:"next"`
	Resume    homeRow   `json:"resume"`
}

func (s *S) registerHome(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/session", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		w.Header().Set("Cache-Control", "no-store")
		return map[string]bool{"emby": s.Emby.Configured(), "tmdb": s.TMDb.Configured(), "offline": s.C115.Configured(), "qb": s.QB.Configured(), "openlist": s.OL.Configured()}, nil
	}))
	mux.HandleFunc("GET /v1/emby/home", j(s.home))
	mux.HandleFunc("POST /v1/emby/item/{id}/state", j(s.setItemState))
}

func (s *S) home(w http.ResponseWriter, r *http.Request) (any, error) {
	ctx := r.Context()
	adult := httpx.Query(r).Bool("adult")
	uid := s.Emby.UserID()
	out := home{Next: homeRow{Name: "接着追剧", Items: []homeTitle{}}, Libraries: []homeRow{}, Resume: homeRow{Name: "继续观看", Items: []homeTitle{}}}
	var wg sync.WaitGroup
	defer wg.Wait()
	sem := make(chan struct{}, 4)
	load := func(row *homeRow, path string, types string) {
		sem <- struct{}{}
		defer func() { <-sem }()
		q := qv("Recursive", "true", "IncludeItemTypes", types, "Limit", "16", "Fields", embyFields+",Overview,Genres,CommunityRating", "EnableImageTypes", "Primary,Backdrop", "ImageTypeLimit", "1", "EnableUserData", "true")
		if uid != "" {
			q.Set("UserId", uid)
		}
		if row.ID != "" {
			q.Set("ParentId", row.ID)
			q.Set("SortBy", "DateCreated")
			q.Set("SortOrder", "Descending")
		}
		var data emby.Items
		if err := s.Emby.Get(ctx, path, q, &data); err != nil {
			slog.Warn("home row failed", "library", row.ID, "err", err)
			row.Error = "未能读取" + row.Name
			return
		}
		for _, it := range data.Items {
			if !adult && s.adultItem(ctx, it) {
				continue
			}
			t := homeTitle{embyBriefT: embyBrief(it), Overview: it.Overview, Genres: it.Genres, Rating: it.CommunityRating, Minutes: it.RunTimeTicks / 600000000}
			if len(it.BackdropImageTags) > 0 && it.BackdropImageTags[0] != "" {
				t.Backdrop = &imgRef{it.ID, it.BackdropImageTags[0]}
			}
			t.Progress, _ = it.UserData["PlayedPercentage"].(float64)
			row.Items = append(row.Items, t)
		}
	}
	path := "/Items"
	if uid != "" {
		path = "/Users/" + uid + "/Items"
		wg.Go(func() { load(&out.Next, "/Shows/NextUp", "Episode") })
		wg.Go(func() { load(&out.Resume, path+"/Resume", "Movie,Episode") })
	}
	views, err := s.Emby.VirtualFolders(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		if v.ItemID == "" || (!adult && isAdultLib(v.Name)) {
			continue
		}
		out.Libraries = append(out.Libraries, homeRow{ID: v.ItemID, Name: v.Name, Items: []homeTitle{}})
	}
	for i := range out.Libraries {
		wg.Go(func() { load(&out.Libraries[i], path, "Movie,Series") })
	}
	return &out, nil
}

// State belongs to the signed-in Emby user. The client never supplies a user id.
func (s *S) setItemState(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b struct {
		Field string
		Value *bool
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	segment := map[string]string{"watched": "PlayedItems", "favorite": "FavoriteItems"}[b.Field]
	if segment == "" || b.Value == nil {
		return nil, httpx.BadRequest("需要指定收藏或观看状态")
	}
	uid := s.Emby.UserID()
	if uid == "" {
		return nil, httpx.Errf(503, "服务端还没登录 Emby 用户")
	}
	method := http.MethodDelete
	if *b.Value {
		method = http.MethodPost
	}
	if err := s.Emby.Send(r.Context(), method, "/Users/"+uid+"/"+segment+"/"+id, nil, nil, nil); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}
