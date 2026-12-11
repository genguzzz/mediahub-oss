package updates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
)

// fakeExport mirrors `npx expo export --platform ios --output-dir dist-ota` plus expoConfig.json,
// packed like scripts/ota.sh does (tar czf x.tgz -C dist-ota .), so entries start with "./".
func fakeExport(t *testing.T) []byte {
	files := map[string]string{
		"./metadata.json": `{"version":0,"bundler":"metro","fileMetadata":{"ios":{"bundle":"_expo/static/js/ios/entry-abc123.hbc",` +
			`"assets":[{"path":"assets/0123456789abcdef","ext":"png"},{"path":"assets/fedcba9876543210","ext":"ttf"}]}}}`,
		"./expoConfig.json":                      `{"name":"app","slug":"app","runtimeVersion":"1.0.0","extra":{"note":"a&b"}}`,
		"./_expo/static/js/ios/entry-abc123.hbc": "BUNDLE",
		"./assets/0123456789abcdef":              "PNGDATA",
		"./assets/fedcba9876543210":              "TTFDATA",
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestPublishAndManifest(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{UpdatesDir: dir, UpdatesBase: "https://media.example.com/updates"}
	mux := http.NewServeMux()
	Register(mux, cfg, nil)

	// Publish like ota.sh: -F bundle=@x.tgz -F runtimeVersion -F commit -F message.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("bundle", "mediahub-ota.tgz")
	_, _ = fw.Write(fakeExport(t))
	_ = mw.WriteField("runtimeVersion", "1.0.0")
	_ = mw.WriteField("commit", "abc1234")
	_ = mw.WriteField("message", "fix: something")
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/admin/updates", &body)
	req.Header.Set("content-type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}
	var pub struct {
		ID        string   `json:"id"`
		CreatedAt string   `json:"createdAt"`
		Platforms []string `json:"platforms"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &pub)
	if pub.ID == "" || len(pub.Platforms) != 1 || pub.Platforms[0] != "ios" {
		t.Fatalf("publish result: %s", rec.Body)
	}

	// Listing.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/admin/updates?runtimeVersion=1.0.0", nil))
	var list []map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || list[0]["id"] != pub.ID || list[0]["commit"] != "abc1234" || list[0]["message"] != "fix: something" {
		t.Fatalf("list: %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/admin/updates?runtimeVersion=9.9.9", nil))
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty list: %q", rec.Body)
	}

	manifestReq := func(current string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/updates/manifest", nil)
		r.Header.Set("expo-platform", "ios")
		r.Header.Set("expo-runtime-version", "1.0.0")
		r.Header.Set("expo-protocol-version", "1")
		r.Header.Set("accept", "multipart/mixed,application/expo+json,application/json")
		if current != "" {
			r.Header.Set("expo-current-update-id", current)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	rec = manifestReq("")
	if rec.Code != 200 {
		t.Fatalf("manifest: %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("expo-protocol-version") != "1" || rec.Header().Get("expo-sfv-version") != "0" ||
		rec.Header().Get("cache-control") != "private, max-age=0" {
		t.Fatalf("headers: %v", rec.Header())
	}
	mt, params, err := mime.ParseMediaType(rec.Header().Get("content-type"))
	if err != nil || mt != "multipart/mixed" || !strings.HasPrefix(params["boundary"], "mediahub-") {
		t.Fatalf("content-type: %q", rec.Header().Get("content-type"))
	}
	mr := multipart.NewReader(rec.Body, params["boundary"])
	part, err := mr.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if part.FormName() != "manifest" || part.Header.Get("content-type") != "application/json; charset=utf-8" {
		t.Fatalf("part headers: %v", part.Header)
	}
	raw, _ := io.ReadAll(part)
	if _, err := mr.NextPart(); err != io.EOF {
		t.Fatalf("expected one part, got %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	base := "https://media.example.com/updates/assets/1.0.0/" + pub.ID + "/"
	if m.ID != pub.ID || m.RuntimeVersion != "1.0.0" || m.LaunchAsset.ContentType != "application/javascript" ||
		m.LaunchAsset.URL != base+"_expo/static/js/ios/entry-abc123.hbc" || m.LaunchAsset.FileExtension != "" {
		t.Fatalf("launch asset: %s", raw)
	}
	// sha256("BUNDLE") base64url, md5("BUNDLE") hex.
	if m.LaunchAsset.Hash != b64urlSHA256([]byte("BUNDLE")) || m.LaunchAsset.Key != md5hex([]byte("BUNDLE")) || strings.ContainsAny(m.LaunchAsset.Hash, "+/=") {
		t.Fatalf("hash/key: %+v", m.LaunchAsset)
	}
	if len(m.Assets) != 2 || m.Assets[0].ContentType != "image/png" || m.Assets[0].FileExtension != ".png" ||
		m.Assets[0].URL != base+"assets/0123456789abcdef" || m.Assets[1].ContentType != "font/ttf" {
		t.Fatalf("assets: %s", raw)
	}
	if !strings.Contains(string(raw), `"extra":{"expoClient":{"name":"app","slug":"app","runtimeVersion":"1.0.0","extra":{"note":"a&b"}},"message":"fix: something","commit":"abc1234"}`) ||
		!strings.Contains(string(raw), `"metadata":{}`) {
		t.Fatalf("extra/metadata: %s", raw)
	}

	// Already on the latest update → 204.
	if rec = manifestReq(pub.ID); rec.Code != 204 {
		t.Fatalf("current: %d", rec.Code)
	}
	// Plain JSON accept → application/expo+json body.
	r := httptest.NewRequest("GET", "/updates/manifest", nil)
	r.Header.Set("expo-platform", "ios")
	r.Header.Set("expo-runtime-version", "1.0.0")
	r.Header.Set("expo-protocol-version", "1")
	r.Header.Set("accept", "application/expo+json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != 200 || rec.Header().Get("content-type") != "application/expo+json" {
		t.Fatalf("json manifest: %d %v", rec.Code, rec.Header())
	}
	// Protocol v0 → 406, bad platform → 400, unknown runtime → 204.
	r.Header.Set("expo-protocol-version", "0")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != 406 {
		t.Fatalf("v0: %d", rec.Code)
	}
	r.Header.Set("expo-platform", "web")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != 400 {
		t.Fatalf("platform: %d", rec.Code)
	}

	// Asset file served from UPDATES_DIR with a long cache.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/updates/assets/1.0.0/"+pub.ID+"/assets/0123456789abcdef", nil))
	if rec.Code != 200 || rec.Body.String() != "PNGDATA" || !strings.Contains(rec.Header().Get("cache-control"), "immutable") {
		t.Fatalf("asset: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	for _, p := range []string{"/updates/assets/1.0.0/" + pub.ID + "/update.json/x", "/updates/assets/../etc/passwd", "/updates/assets/1.0.0/.incoming-x/a"} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code == 200 {
			t.Fatalf("%s served", p)
		}
	}
}

func TestBadUploads(t *testing.T) {
	dir := t.TempDir()
	if _, err := Store(dir, "https://media.example.com/updates", fakeExport(t), "../x", "", ""); err == nil {
		t.Fatal("bad runtimeVersion accepted")
	}
	if _, err := Store(dir, "https://media.example.com/updates", []byte("not a tarball"), "1.0.0", "", ""); err == nil {
		t.Fatal("garbage accepted")
	}
	if got := List(dir, "1.0.0"); len(got) != 0 {
		t.Fatalf("leftovers: %v", got)
	}
}
