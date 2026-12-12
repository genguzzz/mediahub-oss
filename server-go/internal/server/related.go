package server

import (
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"

	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
)

// embyRole: Emby's person types as the item page labels them.
var embyRole = map[string]string{"Director": "导演", "Writer": "编剧", "Producer": "制片", "Composer": "作曲", "Creator": "主创"}

type embyPersonOut struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Role  string  `json:"role"`
	Kind  string  `json:"kind"` // cast | crew
	Photo *imgRef `json:"photo"`
	Tmdb  string  `json:"tmdb,omitempty"`
}

// embyRelated: what the library page shows under an item that is in Emby — its people as Emby has them (works
// without a TMDb id, e.g. AV) and Emby's similar items, which are in the library and playable. The page adds
// TMDb's cast and recommendations itself when the item has a TMDb id. Both run as the signed-in user, so only
// what that user may see comes back; adult items are left out unless 成人内容 is on.
func (s *S) embyRelated(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	adult := r.URL.Query().Get("noAdult") != "1" && auth.AdultAllowed(ctx, s.St)

	var full struct {
		Items []struct {
			People []struct {
				ID              string            `json:"Id"`
				Name            string            `json:"Name"`
				Role            string            `json:"Role"`
				Type            string            `json:"Type"`
				PrimaryImageTag string            `json:"PrimaryImageTag"`
				ProviderIds     map[string]string `json:"ProviderIds"`
			} `json:"People"`
			Studios []struct {
				Name string `json:"Name"`
			} `json:"Studios"`
		} `json:"Items"`
	}
	q := url.Values{"Ids": {id}, "Fields": {"People,Studios"}}
	if uid := s.Emby.UID(ctx); uid != "" {
		q.Set("UserId", uid)
	}
	if err := s.Emby.UserGet(ctx, "/Items", q, &full); err != nil {
		return nil, err
	}
	people := []embyPersonOut{}
	studios := []string{}
	if len(full.Items) > 0 {
		cast, crew := []embyPersonOut{}, []embyPersonOut{}
		for _, p := range full.Items[0].People {
			if p.Name == "" {
				continue
			}
			o := embyPersonOut{ID: p.ID, Name: p.Name, Tmdb: p.ProviderIds["Tmdb"]}
			if p.PrimaryImageTag != "" {
				o.Photo = &imgRef{p.ID, p.PrimaryImageTag}
			}
			if p.Type == "Actor" || p.Type == "GuestStar" {
				o.Kind, o.Role = "cast", p.Role
				if len(cast) < 30 {
					cast = append(cast, o)
				}
			} else if role, ok := embyRole[p.Type]; ok {
				o.Kind, o.Role = "crew", role
				if len(crew) < 8 {
					crew = append(crew, o)
				}
			}
		}
		rank := map[string]int{"导演": 0, "主创": 1, "编剧": 2, "制片": 3, "作曲": 4}
		sort.SliceStable(crew, func(a, b int) bool { return rank[crew[a].Role] < rank[crew[b].Role] })
		people = append(crew, cast...)
		for _, st := range full.Items[0].Studios {
			if st.Name != "" && len(studios) < 6 {
				studios = append(studios, st.Name)
			}
		}
	}

	var sim struct {
		Items []emby.Item `json:"Items"`
	}
	sq := url.Values{"Limit": {strconv.Itoa(24)}, "Fields": {embyFields}}
	if uid := s.Emby.UID(ctx); uid != "" {
		sq.Set("UserId", uid)
	}
	similar := []embyBriefT{}
	if err := s.Emby.UserGet(ctx, "/Items/"+id+"/Similar", sq, &sim); err != nil {
		// the people above are still worth showing; the row says what failed
		slog.Warn("emby similar failed", "mod", "emby", "item", id, "err", err)
		return map[string]any{"people": people, "studios": studios, "similar": similar, "similarError": "未能读取相似条目"}, nil
	}
	for _, i := range sim.Items {
		if !adult && s.adultItem(ctx, i) {
			continue
		}
		similar = append(similar, embyBrief(i))
		if len(similar) == 16 {
			break
		}
	}
	return map[string]any{"people": people, "studios": studios, "similar": similar}, nil
}
