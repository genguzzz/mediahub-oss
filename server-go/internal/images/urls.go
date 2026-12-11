package images

import (
	"net/url"
	"regexp"
	"strings"
)

// Where the app loads each image from (port of server/src/imageUrls.ts). Sources the phone can reach are
// handed out as their own https URL; the rest go through the backend (/v1/img/ext). Emby images have their own route.
const (
	directRe  = `^(image\.tmdb\.org|lain\.bgm\.tv|[a-z0-9]+\.doubanio\.com|c\d\.jdbstatic\.com|vdownload\.hembed\.com)$`
	proxiedRe = `^(assets-cdn\.jable\.tv|hanime-cdn\.com)$`
)

var (
	direct  = regexp.MustCompile(directRe)
	proxied = regexp.MustCompile(proxiedRe)
	// extHosts: hosts /v1/img/ext still serves (direct ones too, for older app builds).
	extHosts = regexp.MustCompile(directRe + "|" + proxiedRe)
	// Bangumi's "l" cover is the original scan; its resizer serves 400 px wide.
	bgmCover = regexp.MustCompile(`^https://lain\.bgm\.tv/pic/cover/[lcm]/`)
	tmdbFile = regexp.MustCompile(`([A-Za-z0-9_-]+\.(?:jpg|jpeg|png|webp))$`)
)

// normURL parses src with http upgraded to https, roughly like WHATWG `new URL(...)`.
func normURL(src string) (*url.URL, bool) {
	if strings.HasPrefix(src, "http:") {
		src = "https:" + src[len("http:"):]
	}
	u, err := url.Parse(src)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	if u.Path == "" {
		u.Path = "/"
	}
	return u, true
}

func ptr(s string) *string { return &s }

// ExtURL maps an outside image URL to where the app loads it: the https URL itself for direct hosts,
// "/v1/img/ext?u=..." for proxied hosts, nil otherwise.
func ExtURL(src string) *string {
	if src == "" {
		return nil
	}
	u, ok := normURL(src)
	if !ok {
		return nil
	}
	s := u.String()
	host := u.Hostname()
	if direct.MatchString(host) {
		if bgmCover.MatchString(s) {
			s = bgmCover.ReplaceAllLiteralString(s, "https://lain.bgm.tv/r/400/pic/cover/l/")
		}
		return &s
	}
	if proxied.MatchString(host) {
		return ptr("/v1/img/ext?u=" + encodeURIComponent(s))
	}
	return nil
}

// TMDBPath: "https://image.tmdb.org/t/p/original/abc.jpg" or "/abc.jpg" → "https://image.tmdb.org/t/p/<size>/abc.jpg".
// size "" means w342 (the TS default). The app loads TMDb images directly, like the TS server handed out.
func TMDBPath(p string, size string) *string {
	if p == "" {
		return nil
	}
	if size == "" {
		size = "w342"
	}
	m := tmdbFile.FindStringSubmatch(p)
	if m == nil {
		return nil
	}
	return ptr("https://image.tmdb.org/t/p/" + size + "/" + m[1])
}

// PosterPath maps any poster URL (TMDb path or URL, Douban, Bangumi, ...) to where the app loads it, at w342.
func PosterPath(p string) *string { return PosterPathSize(p, "") }

// PosterPathSize is PosterPath with a TMDb size ("" = w342).
func PosterPathSize(p, size string) *string {
	if p == "" {
		return nil
	}
	if strings.Contains(p, "image.tmdb.org") || strings.HasPrefix(p, "/") {
		return TMDBPath(p, size)
	}
	return ExtURL(p)
}

// encodeURIComponent matches the JS function (unreserved: A-Z a-z 0-9 - _ . ! ~ * ' ( )).
func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}
