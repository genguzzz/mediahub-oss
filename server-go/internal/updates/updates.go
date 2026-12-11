// Package updates: self-hosted Expo Updates (protocol v1) server, port of server/src/updates.ts.
// Layout: <UpdatesDir>/<runtimeVersion>/<updateId>/{update.json, dist files...}
// update.json holds the precomputed manifest per platform. Asset URLs in manifests point at
// UPDATES_BASE/assets/<rv>/<id>/<path>; nginx may serve them, and GET /updates/assets/ serves them too.
package updates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

var log = slog.With("mod", "updates")

var safe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var mimeByExt = map[string]string{
	"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp",
	"svg": "image/svg+xml", "ttf": "font/ttf", "otf": "font/otf", "woff": "font/woff", "woff2": "font/woff2",
	"json": "application/json", "mp3": "audio/mpeg", "m4a": "audio/mp4", "wav": "audio/wav",
}

// MaxBundle is the upload limit for one tarball (same as the Fastify multipart limit).
const MaxBundle = 60 << 20

type Asset struct {
	Hash          string `json:"hash"`
	Key           string `json:"key"`
	ContentType   string `json:"contentType"`
	FileExtension string `json:"fileExtension,omitempty"`
	URL           string `json:"url"`
}

type Manifest struct {
	ID             string            `json:"id"`
	CreatedAt      string            `json:"createdAt"`
	RuntimeVersion string            `json:"runtimeVersion"`
	LaunchAsset    Asset             `json:"launchAsset"`
	Assets         []Asset           `json:"assets"`
	Metadata       map[string]string `json:"metadata"`
	Extra          json.RawMessage   `json:"extra"`
}

type Record struct {
	ID             string              `json:"id"`
	CreatedAt      string              `json:"createdAt"`
	RuntimeVersion string              `json:"runtimeVersion"`
	Message        string              `json:"message"`
	Commit         string              `json:"commit"`
	Manifests      map[string]Manifest `json:"manifests"` // by platform
}

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// isoNow matches JS Date.toISOString().
func isoNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func b64urlSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(s[:])
}

func md5hex(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

// untar extracts a .tar.gz into dir: regular files and directories only, no paths escaping dir.
func untar(tgz []byte, dir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return fmt.Errorf("not a gzip tarball: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("bad tarball: %w", err)
		}
		name := path.Clean("/" + h.Name)[1:]
		if name == "" {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
}

type exportMeta struct {
	FileMetadata map[string]struct {
		Bundle string `json:"bundle"`
		Assets []struct {
			Path string `json:"path"`
			Ext  string `json:"ext"`
		} `json:"assets"`
	} `json:"fileMetadata"`
}

// Store unpacks a .tar.gz of `expo export` output (plus expoConfig.json at its root) as a new update.
func Store(dir, base string, tarball []byte, runtimeVersion, message, commit string) (*Record, error) {
	if !safe.MatchString(runtimeVersion) {
		return nil, httpx.BadRequest("bad runtimeVersion")
	}
	id := uuid4()
	createdAt := isoNow()
	tmp := filepath.Join(dir, ".incoming-"+id)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, err
	}
	rec, err := func() (*Record, error) {
		if err := untar(tarball, tmp); err != nil {
			return nil, httpx.BadRequest(err.Error())
		}
		raw, err := os.ReadFile(filepath.Join(tmp, "metadata.json"))
		if err != nil {
			return nil, httpx.BadRequest("metadata.json missing")
		}
		var meta exportMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, httpx.BadRequest("metadata.json invalid")
		}
		expoClient := json.RawMessage("{}")
		if b, err := os.ReadFile(filepath.Join(tmp, "expoConfig.json")); err == nil && json.Valid(b) {
			expoClient = b
		}
		// Key order as in the TS version: expoClient, message, commit.
		extra := orderedExtra(expoClient, message, commit)

		urlBase := fmt.Sprintf("%s/assets/%s/%s", base, runtimeVersion, id)
		describe := func(rel string, launch bool, ext string) (Asset, error) {
			if strings.Contains(rel, "..") {
				return Asset{}, httpx.BadRequest("bad asset path " + rel)
			}
			b, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(rel)))
			if err != nil {
				return Asset{}, httpx.BadRequest("missing asset " + rel)
			}
			a := Asset{Hash: b64urlSHA256(b), Key: md5hex(b), URL: urlBase + "/" + rel}
			if launch {
				a.ContentType = "application/javascript"
			} else {
				a.ContentType = mimeByExt[ext]
				if a.ContentType == "" {
					a.ContentType = "application/octet-stream"
				}
				a.FileExtension = "." + ext
			}
			return a, nil
		}

		manifests := map[string]Manifest{}
		for platform, fm := range meta.FileMetadata {
			launch, err := describe(fm.Bundle, true, "")
			if err != nil {
				return nil, err
			}
			assets := make([]Asset, 0, len(fm.Assets))
			for _, a := range fm.Assets {
				d, err := describe(a.Path, false, a.Ext)
				if err != nil {
					return nil, err
				}
				assets = append(assets, d)
			}
			manifests[platform] = Manifest{ID: id, CreatedAt: createdAt, RuntimeVersion: runtimeVersion,
				LaunchAsset: launch, Assets: assets, Metadata: map[string]string{}, Extra: extra}
		}
		if len(manifests) == 0 {
			return nil, httpx.BadRequest("metadata.json has no platforms")
		}
		rec := &Record{ID: id, CreatedAt: createdAt, RuntimeVersion: runtimeVersion, Message: message, Commit: commit, Manifests: manifests}
		b, err := marshal(rec)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(tmp, "update.json"), b, 0o644); err != nil {
			return nil, err
		}
		rvDir := filepath.Join(dir, runtimeVersion)
		if err := os.MkdirAll(rvDir, 0o755); err != nil {
			return nil, err
		}
		return rec, os.Rename(tmp, filepath.Join(rvDir, id))
	}()
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	return rec, nil
}

func orderedExtra(expoClient json.RawMessage, message, commit string) json.RawMessage {
	m, _ := marshal(message)
	c, _ := marshal(commit)
	var buf bytes.Buffer
	buf.WriteString(`{"expoClient":`)
	_ = json.Compact(&buf, expoClient)
	buf.WriteString(`,"message":`)
	buf.Write(m)
	buf.WriteString(`,"commit":`)
	buf.Write(c)
	buf.WriteString("}")
	return buf.Bytes()
}

// List returns the updates of one runtime version, newest first.
func List(dir, runtimeVersion string) []Record {
	out := []Record{}
	if !safe.MatchString(runtimeVersion) {
		return out
	}
	rvDir := filepath.Join(dir, runtimeVersion)
	ents, err := os.ReadDir(rvDir)
	if err != nil {
		return out
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(rvDir, e.Name(), "update.json"))
		if err != nil {
			continue // incomplete dir
		}
		var r Record
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

type response struct {
	ContentType string
	Body        []byte
	UpdateID    string
}

// manifestResponse builds the protocol response; nil means nothing to do (204).
func manifestResponse(dir, platform, runtimeVersion, current, accept string) (*response, error) {
	var latest *Record
	for _, u := range List(dir, runtimeVersion) {
		if _, ok := u.Manifests[platform]; ok {
			latest = &u
			break
		}
	}
	if latest == nil || latest.ID == current {
		return nil, nil
	}
	manifest, err := marshal(latest.Manifests[platform])
	if err != nil {
		return nil, err
	}
	if !strings.Contains(accept, "multipart/mixed") && acceptJSON.MatchString(accept) {
		return &response{ContentType: "application/expo+json", Body: manifest, UpdateID: latest.ID}, nil
	}
	boundary := "mediahub-" + uuid4()
	var b bytes.Buffer
	b.WriteString("--" + boundary + "\r\n")
	b.WriteString("content-disposition: form-data; name=\"manifest\"\r\n")
	b.WriteString("content-type: application/json; charset=utf-8\r\n\r\n")
	b.Write(manifest)
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return &response{ContentType: "multipart/mixed; boundary=" + boundary, Body: b.Bytes(), UpdateID: latest.ID}, nil
}

var acceptJSON = regexp.MustCompile(`application/(expo\+)?json`)

// Register adds this package's routes.
func Register(mux *http.ServeMux, cfg *config.Config, em *emby.Client) {
	dir, base := cfg.UpdatesDir, strings.TrimRight(cfg.UpdatesBase, "/")

	mux.HandleFunc("GET /updates/manifest", func(w http.ResponseWriter, r *http.Request) {
		h := r.Header
		platform, rv, current := h.Get("expo-platform"), h.Get("expo-runtime-version"), h.Get("expo-current-update-id")
		w.Header().Set("expo-protocol-version", "1")
		w.Header().Set("expo-sfv-version", "0")
		w.Header().Set("cache-control", "private, max-age=0")
		if platform != "ios" && platform != "android" {
			httpx.Write(w, 400, map[string]string{"error": "bad expo-platform"})
			return
		}
		pv := h.Get("expo-protocol-version")
		if pv == "" {
			pv = "0"
		}
		if pv != "1" {
			httpx.Write(w, 406, map[string]string{"error": "protocol v1 only"})
			return
		}
		res, err := manifestResponse(dir, platform, rv, current, h.Get("accept"))
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		served := ""
		if res != nil {
			served = res.UpdateID
		}
		log.Info("updates manifest", "rid", httpx.RequestID(r), "platform", platform, "runtimeVersion", rv, "current", current, "served", served)
		if res == nil {
			w.WriteHeader(204)
			return
		}
		w.Header().Set("content-type", res.ContentType)
		w.WriteHeader(200)
		_, _ = w.Write(res.Body)
	})

	mux.HandleFunc("POST /admin/updates", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		r.Body = http.MaxBytesReader(w, r.Body, MaxBundle+1<<20)
		mr, err := r.MultipartReader()
		if err != nil {
			return nil, httpx.BadRequest("expected multipart/form-data")
		}
		fields := map[string]string{}
		var tarball []byte
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				var mbe *http.MaxBytesError
				if errors.As(err, &mbe) {
					return nil, httpx.Errf(413, "request file too large")
				}
				return nil, httpx.BadRequest("bad multipart body")
			}
			if p.FileName() != "" {
				if tarball != nil {
					return nil, httpx.BadRequest("only one file allowed")
				}
				b, err := io.ReadAll(io.LimitReader(p, MaxBundle+1))
				if err != nil {
					return nil, httpx.BadRequest("bad multipart body")
				}
				if len(b) > MaxBundle {
					return nil, httpx.Errf(413, "request file too large")
				}
				tarball = b
			} else {
				b, err := io.ReadAll(io.LimitReader(p, 64<<10))
				if err != nil {
					return nil, httpx.BadRequest("bad multipart body")
				}
				fields[p.FormName()] = string(b)
			}
			p.Close()
		}
		rv, ok := fields["runtimeVersion"]
		if !ok {
			return nil, httpx.BadRequest("")
		}
		if tarball == nil {
			return nil, httpx.BadRequest("missing bundle")
		}
		rec, err := Store(dir, base, tarball, rv, fields["message"], fields["commit"])
		if err != nil {
			return nil, err
		}
		log.Info("update published", "rid", httpx.RequestID(r), "id", rec.ID, "runtimeVersion", rec.RuntimeVersion, "bytes", len(tarball), "message", rec.Message)
		platforms := make([]string, 0, len(rec.Manifests))
		for p := range rec.Manifests {
			platforms = append(platforms, p)
		}
		sort.Strings(platforms)
		return map[string]any{"id": rec.ID, "createdAt": rec.CreatedAt, "platforms": platforms}, nil
	}))

	mux.HandleFunc("GET /admin/updates", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		rv, ok := r.URL.Query()["runtimeVersion"]
		if !ok {
			return nil, httpx.BadRequest("")
		}
		type item struct {
			ID        string `json:"id"`
			CreatedAt string `json:"createdAt"`
			Message   string `json:"message"`
			Commit    string `json:"commit"`
		}
		out := []item{}
		for _, u := range List(dir, rv[0]) {
			out = append(out, item{u.ID, u.CreatedAt, u.Message, u.Commit})
		}
		return out, nil
	}))

	// Asset files (what nginx serves in the TS deployment): immutable, never from .incoming-* dirs.
	mux.HandleFunc("GET /updates/assets/{path...}", func(w http.ResponseWriter, r *http.Request) {
		rel := r.PathValue("path")
		parts := strings.Split(rel, "/")
		if len(parts) < 3 {
			http.NotFound(w, r)
			return
		}
		for _, s := range parts {
			if s == "" || strings.HasPrefix(s, ".") {
				http.NotFound(w, r)
				return
			}
		}
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			http.NotFound(w, r)
			return
		}
		ct := mime.TypeByExtension(path.Ext(rel))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("content-type", ct)
		w.Header().Set("cache-control", "public, max-age=31536000, immutable")
		http.ServeContent(w, r, "", st.ModTime(), f)
	})
}

// marshal is json.Marshal without HTML escaping (like JSON.stringify).
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
