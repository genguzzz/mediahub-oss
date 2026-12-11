// Package imgurl: where the app loads each outside image from (port of server/src/imageUrls.ts). Sources the
// phone can reach are handed out as their own https URL (the app adds the Referer Douban / JavDB require); the
// rest go through the backend (/v1/img/ext): Jable's CDN sits behind Cloudflare, hanime-cdn is slow.
package imgurl

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
)

const (
	directHosts  = `^(image\.tmdb\.org|lain\.bgm\.tv|[a-z0-9]+\.doubanio\.com|c\d\.jdbstatic\.com|vdownload\.hembed\.com)$`
	proxiedHosts = `^(assets-cdn\.jable\.tv|hanime-cdn\.com)$`
)

var (
	direct  = regexp.MustCompile(directHosts)
	proxied = regexp.MustCompile(proxiedHosts)
	// ExtHosts: hosts /v1/img/ext still serves (direct ones too, so older app builds keep working).
	ExtHosts = regexp.MustCompile(directHosts + "|" + proxiedHosts)
	// Bangumi's "l" cover is the original scan (several MB); its resizer serves 400 px wide.
	bgmCover = regexp.MustCompile(`^https://lain\.bgm\.tv/pic/cover/[lcm]/`)
	tmdbFile = regexp.MustCompile(`([A-Za-z0-9_-]+\.(?:jpg|jpeg|png|webp))$`)
	httpPfx  = regexp.MustCompile(`^http:`)
)

// Parse reads an absolute image URL, upgrading http to https; nil when it isn't one.
func Parse(src string) *url.URL {
	u, err := url.Parse(httpPfx.ReplaceAllString(strings.TrimSpace(src), "https:"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil
	}
	u.Host = strings.ToLower(u.Host)
	return u
}

// ExtURL maps an outside image URL to what the app loads; nil for hosts that are not served.
func ExtURL(src string) *string {
	if src == "" {
		return nil
	}
	u := Parse(src)
	if u == nil {
		return nil
	}
	s := u.String()
	host := u.Hostname()
	if direct.MatchString(host) {
		if bgmCover.MatchString(s) {
			s = bgmCover.ReplaceAllString(s, "https://lain.bgm.tv/r/400/pic/cover/l/")
		}
		return &s
	}
	if proxied.MatchString(host) {
		v := "/v1/img/ext?u=" + EncodeURIComponent(s)
		return &v
	}
	return nil
}

// TMDbPath: "https://image.tmdb.org/t/p/original/abc.jpg" or "/abc.jpg" → "https://image.tmdb.org/t/p/w342/abc.jpg".
func TMDbPath(src, size string) *string {
	if size == "" {
		size = "w342"
	}
	m := tmdbFile.FindStringSubmatch(src)
	if src == "" || m == nil {
		return nil
	}
	v := "https://image.tmdb.org/t/p/" + size + "/" + m[1]
	return &v
}

// PosterPath maps any poster URL to where the app loads it.
func PosterPath(src, size string) *string {
	if src == "" {
		return nil
	}
	if strings.Contains(src, "image.tmdb.org") || strings.HasPrefix(src, "/") {
		return TMDbPath(src, size)
	}
	return ExtURL(src)
}

// SourceOf maps an image host to its source, for its egress.
func SourceOf(host string) egress.Source {
	switch {
	case strings.HasSuffix(host, "jdbstatic.com"):
		return egress.Javdb
	case strings.HasSuffix(host, "hanime-cdn.com"):
		return egress.Hanime
	case strings.HasSuffix(host, "jable.tv"):
		return egress.Jable
	case strings.HasSuffix(host, "doubanio.com"):
		return egress.Douban
	case strings.HasSuffix(host, "bgm.tv"):
		return egress.Bangumi
	}
	return egress.TMDb
}

// EncodeURIComponent escapes like JavaScript's encodeURIComponent.
func EncodeURIComponent(s string) string {
	const keep = "-_.!~*'()"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(keep, c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hex(c)))
		}
	}
	return b.String()
}

func hex(c byte) string {
	const d = "0123456789abcdef"
	return string([]byte{d[c>>4], d[c&15]})
}
