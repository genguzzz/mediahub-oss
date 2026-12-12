package config

import (
	"net"
	"net/url"
	"strings"
)

// InternalURL says why a URL cannot be opened from outside this host (an iPhone, a TV, the Emby web client), or ""
// when it looks public. A strm holds such a URL: Emby hands it to the client (through go-emby2openlist's 307), so
// a container name such as http://emby-openlist:5244, localhost or a private address plays nowhere but here.
func InternalURL(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Hostname() == "" {
		return "不是完整的地址"
	}
	h := strings.ToLower(p.Hostname())
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return "是内网地址 " + h
		}
		return ""
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || !strings.Contains(h, ".") {
		return "是本机或容器内部的名字 " + h
	}
	return ""
}

// OpenListPublicProblem: why OPENLIST_PUBLIC (the base written into every strm) is wrong, or "".
func (c *Config) OpenListPublicProblem() string {
	if why := InternalURL(c.OpenListPublic); why != "" {
		return "OPENLIST_PUBLIC（写进 strm 的地址 " + c.OpenListPublic + "）" + why + "，iPhone 和 Emby 客户端都打不开"
	}
	return ""
}
