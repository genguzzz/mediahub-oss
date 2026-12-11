// Package emby: the Emby admin API (EMBY_API_KEY: library JSON, images, refresh, scan, users, tasks) and the
// push listener — Emby sends LibraryChanged only to signed-in user sessions, so the server signs in with the
// app's account (EMBY_USER/EMBY_PASS) and listens on /embywebsocket (same as server/src/embyEvents.ts).
package emby

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

type Client struct {
	URL, Key   string
	User, Pass string
	LibRoot    string

	mu      sync.Mutex
	Status  EventStatus
	onItems func(ids []string)
}

type EventStatus struct {
	Connected bool   `json:"connected"`
	Since     int64  `json:"since"`
	Events    int    `json:"events"`
	Forwarded int    `json:"forwarded"`
	LastEvent int64  `json:"lastEvent"`
	LastError string `json:"lastError"`
	UserID    string `json:"userId"`
}

func New(u, key, user, pass, libRoot string) *Client {
	return &Client{URL: strings.TrimRight(u, "/"), Key: key, User: user, Pass: pass, LibRoot: libRoot}
}

func (c *Client) Configured() bool { return c.URL != "" && c.Key != "" }

func (c *Client) UserID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Status.UserID
}

func (c *Client) StatusCopy() EventStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Status
}

func (c *Client) endpoint(p string, q url.Values) string {
	if q == nil {
		q = url.Values{}
	}
	q.Set("api_key", c.Key)
	return c.URL + "/emby" + p + "?" + q.Encode()
}

// Get reads JSON from the admin API. p is an Emby path like /Items; q the query.
func (c *Client) Get(ctx context.Context, p string, q url.Values, out any) error {
	if !c.Configured() {
		return httpx.Errf(503, "没有配置 Emby（EMBY_URL / EMBY_API_KEY）")
	}
	return httpx.GetJSON(ctx, c.endpoint(p, q), nil, 30*time.Second, out)
}

// Send posts / deletes with an optional JSON body.
func (c *Client) Send(ctx context.Context, method, p string, q url.Values, body any, out any) error {
	if !c.Configured() {
		return httpx.Errf(503, "没有配置 Emby（EMBY_URL / EMBY_API_KEY）")
	}
	if body == nil && method == "POST" {
		body = map[string]any{}
	}
	return httpx.SendJSON(ctx, method, c.endpoint(p, q), nil, body, 120*time.Second, out)
}

// Raw proxies one request (images, subtitle tracks) and returns the body and content type.
func (c *Client) Raw(ctx context.Context, p string, q url.Values) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.endpoint(p, q), nil)
	res, err := httpx.Client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, "", fmt.Errorf("Emby %s: %d", p, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 30<<20))
	return b, res.Header.Get("content-type"), err
}

// ---------- typed helpers ----------

type Item struct {
	ID                    string            `json:"Id"`
	Name                  string            `json:"Name,omitempty"`
	OriginalTitle         string            `json:"OriginalTitle,omitempty"`
	Type                  string            `json:"Type,omitempty"`
	ProductionYear        int               `json:"ProductionYear,omitempty"`
	SeriesName            string            `json:"SeriesName,omitempty"`
	SeriesID              string            `json:"SeriesId,omitempty"`
	ParentIndexNumber     *int              `json:"ParentIndexNumber,omitempty"`
	IndexNumber           *int              `json:"IndexNumber,omitempty"`
	ImageTags             map[string]string `json:"ImageTags,omitempty"`
	SeriesPrimaryImageTag string            `json:"SeriesPrimaryImageTag,omitempty"`
	BackdropImageTags     []string          `json:"BackdropImageTags,omitempty"`
	ProviderIds           map[string]string `json:"ProviderIds,omitempty"`
	DateCreated           string            `json:"DateCreated,omitempty"`
	ChildCount            *int              `json:"ChildCount,omitempty"`
	RecursiveItemCount    *int              `json:"RecursiveItemCount,omitempty"`
	Overview              string            `json:"Overview,omitempty"`
	Path                  string            `json:"Path,omitempty"`
	Genres                []string          `json:"Genres,omitempty"`
	CommunityRating       *float64          `json:"CommunityRating,omitempty"`
	RunTimeTicks          int64             `json:"RunTimeTicks,omitempty"`
	PremiereDate          string            `json:"PremiereDate,omitempty"`
	Status                string            `json:"Status,omitempty"`
	UserData              map[string]any    `json:"UserData,omitempty"`
	MediaSources          []MediaSource     `json:"MediaSources,omitempty"`
}

type MediaSource struct {
	ID           string        `json:"Id"`
	Path         string        `json:"Path,omitempty"`
	Container    string        `json:"Container,omitempty"`
	Size         *int64        `json:"Size,omitempty"`
	Bitrate      *int64        `json:"Bitrate,omitempty"`
	MediaStreams []MediaStream `json:"MediaStreams,omitempty"`
}

type MediaStream struct {
	Index        int    `json:"Index"`
	Type         string `json:"Type"`
	Codec        string `json:"Codec,omitempty"`
	Language     string `json:"Language,omitempty"`
	DisplayTitle string `json:"DisplayTitle,omitempty"`
	Title        string `json:"Title,omitempty"`
	IsExternal   bool   `json:"IsExternal,omitempty"`
	IsDefault    bool   `json:"IsDefault,omitempty"`
	Width        int    `json:"Width,omitempty"`
	Height       int    `json:"Height,omitempty"`
	Channels     int    `json:"Channels,omitempty"`
	Path         string `json:"Path,omitempty"`
}

type Items struct {
	Items            []Item `json:"Items"`
	TotalRecordCount int    `json:"TotalRecordCount"`
}

type VirtualFolder struct {
	Name           string   `json:"Name"`
	ItemID         string   `json:"ItemId"`
	CollectionType string   `json:"CollectionType,omitempty"`
	Locations      []string `json:"Locations,omitempty"`
}

func (c *Client) Items(ctx context.Context, q url.Values) (*Items, error) {
	var r Items
	err := c.Get(ctx, "/Items", q, &r)
	return &r, err
}

func (c *Client) VirtualFolders(ctx context.Context) ([]VirtualFolder, error) {
	var r []VirtualFolder
	err := c.Get(ctx, "/Library/VirtualFolders", nil, &r)
	return r, err
}

// FindByProvider returns the first item with ProviderIds[provider]=id of the given type ("Movie" / "Series").
func (c *Client) FindByProvider(ctx context.Context, provider, id, itemType string) (*Item, error) {
	r, err := c.Items(ctx, url.Values{"Recursive": {"true"}, "IncludeItemTypes": {itemType}, "AnyProviderIdEquals": {provider + "." + id},
		"Fields": {"Path,ProviderIds,ProductionYear"}})
	if err != nil || len(r.Items) == 0 {
		return nil, err
	}
	return &r.Items[0], nil
}

// RefreshItem re-reads one item (new episodes, replaced files); replace=true rewrites metadata and images.
func (c *Client) RefreshItem(ctx context.Context, id string, replace bool) error {
	mode := "Default"
	if replace {
		mode = "FullRefresh"
	}
	rep := fmt.Sprint(replace)
	return c.Send(ctx, "POST", "/Items/"+id+"/Refresh", url.Values{"Recursive": {"true"}, "MetadataRefreshMode": {mode},
		"ImageRefreshMode": {mode}, "ReplaceAllMetadata": {rep}, "ReplaceAllImages": {rep}}, nil, nil)
}

// Updated announces new folders (Emby scans just those paths).
func (c *Client) Updated(ctx context.Context, paths []string) error {
	ups := make([]map[string]string, 0, len(paths))
	for _, p := range paths {
		ups = append(ups, map[string]string{"Path": p, "UpdateType": "Created"})
	}
	return c.Send(ctx, "POST", "/Library/Media/Updated", nil, map[string]any{"Updates": ups}, nil)
}

// Nudge: the work is in the library already (by provider id) → refresh that item; otherwise announce the folders.
func (c *Client) Nudge(ctx context.Context, paths []string, provider, pid, itemType string) string {
	if provider != "" && pid != "" {
		if it, err := c.FindByProvider(ctx, provider, pid, itemType); err == nil && it != nil {
			if c.RefreshItem(ctx, it.ID, false) == nil {
				return "refresh"
			}
		}
	}
	if err := c.Updated(ctx, paths); err != nil {
		slog.Warn("emby updated failed", "mod", "emby", "err", err)
	}
	return "updated"
}

// ---------- push listener ----------

const embyAuth = `MediaBrowser Client="MediaHubServer", Device="server", DeviceId="mediahub-server-go", Version="1.0"`

// Login signs in as the app's user; returns the access token and user id.
func (c *Client) Login(ctx context.Context) (string, string, error) {
	var r struct {
		AccessToken string
		User        struct{ Id string }
	}
	err := httpx.SendJSON(ctx, "POST", c.URL+"/emby/Users/AuthenticateByName", map[string]string{"x-emby-authorization": embyAuth},
		map[string]string{"Username": c.User, "Pw": c.Pass}, 30*time.Second, &r)
	if err != nil {
		return "", "", err
	}
	return r.AccessToken, r.User.Id, nil
}

// Listen keeps a websocket open and calls onItems with changed item ids (debounced 3 s). Returns at once.
func (c *Client) Listen(ctx context.Context, onItems func(ids []string)) {
	if c.User == "" || c.URL == "" {
		return
	}
	c.onItems = onItems
	go func() {
		backoff := 5 * time.Second
		for ctx.Err() == nil {
			err := c.listenOnce(ctx)
			c.mu.Lock()
			c.Status.Connected = false
			if err != nil {
				c.Status.LastError = err.Error()
			}
			c.mu.Unlock()
			slog.Warn("emby events closed", "mod", "emby-events", "err", err, "retry", backoff.String())
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 5*time.Minute)
		}
	}()
}

func (c *Client) listenOnce(ctx context.Context) error {
	token, uid, err := c.Login(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.Status.UserID = uid
	c.mu.Unlock()
	wsURL := strings.Replace(c.URL, "http", "ws", 1) + "/embywebsocket?api_key=" + url.QueryEscape(token) + "&deviceId=mediahub-server-go"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4 << 20)
	c.mu.Lock()
	c.Status.Connected, c.Status.Since, c.Status.LastError = true, time.Now().UnixMilli(), ""
	c.mu.Unlock()
	slog.Info("emby events connected", "mod", "emby-events")

	send := func(t string) { _ = conn.Write(ctx, websocket.MessageText, []byte(`{"MessageType":"`+t+`"}`)) }
	keep := time.NewTicker(30 * time.Second)
	defer keep.Stop()
	go func() {
		for range keep.C {
			send("KeepAlive")
		}
	}()
	var pmu sync.Mutex
	pending := map[string]bool{}
	var timer *time.Timer
	flush := func() {
		pmu.Lock()
		ids := make([]string, 0, len(pending))
		for id := range pending {
			ids = append(ids, id)
		}
		pending = map[string]bool{}
		pmu.Unlock()
		if len(ids) > 0 && c.onItems != nil {
			c.onItems(ids)
			c.mu.Lock()
			c.Status.Forwarded += len(ids)
			c.mu.Unlock()
		}
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var m struct {
			MessageType string
			Data        json.RawMessage
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.MessageType == "ForceKeepAlive" {
			send("KeepAlive")
		}
		if m.MessageType != "LibraryChanged" {
			continue
		}
		var d struct{ ItemsAdded, ItemsUpdated []string }
		_ = json.Unmarshal(m.Data, &d)
		ids := append(d.ItemsAdded, d.ItemsUpdated...)
		if len(ids) == 0 {
			continue
		}
		c.mu.Lock()
		c.Status.Events++
		c.Status.LastEvent = time.Now().UnixMilli()
		c.mu.Unlock()
		pmu.Lock()
		for _, id := range ids {
			pending[id] = true
		}
		if timer != nil {
			timer.Stop()
		}
		timer = time.AfterFunc(3*time.Second, flush)
		pmu.Unlock()
	}
}
