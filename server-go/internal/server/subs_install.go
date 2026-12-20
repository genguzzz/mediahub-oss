package server

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
)

var subLangCode = regexp.MustCompile(`^[a-z]{2,6}$`)

// subsInstall: POST /v1/emby/item/{id}/subtitles/install {source, target=library|115, lang=chs, align=true} →
// {ok, path, offset, shifted}. Writes the subtitle beside the item's strm in the library (Emby picks it up as an
// external track) or beside the video on 115, then refreshes the item in Emby. ASS / SSA are first checked
// against the audio and shifted when they are off by more than 0.3 s. Port of the plugin's /hub/subs/install.
//
// source: an online file from /v1/subs/search or /v1/subs/files (xunlei: / assrt:<id>/<n> / sub_share:), a file
// in 115 or the library ("file:<OpenList path>"), or a link ("url:http(s)://…", ≤ 5 MB). The written file is
// UTF-8 (many Chinese .srt are GBK).
func (s *S) subsInstall(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	b := struct {
		Source string `json:"source"`
		Target string `json:"target"`
		Lang   string `json:"lang"`
		Align  *bool  `json:"align"`
	}{Target: "library", Lang: "chs"}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	if n := runeLen(b.Source); n < 5 || n > 2000 || b.Target != "library" && b.Target != "115" || !subLangCode.MatchString(b.Lang) {
		return nil, httpx.BadRequest("")
	}
	align := b.Align == nil || *b.Align
	// the install (download, ffmpeg over 10 minutes of audio, upload) runs to the end even if the app gives up
	ctx := context.WithoutCancel(r.Context())

	it, err := s.embyFull(ctx, id)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(it.Path, ".strm") {
		return nil, httpx.Errf(400, "这个条目不是 strm，不能装字幕")
	}
	strm := s.libOL(it.Path)
	if strm == "" {
		return nil, httpx.Errf(404, "媒体库里没有这个 strm")
	}
	if e, err := s.OL.GetEntry(ctx, strm); err != nil {
		return nil, err
	} else if e == nil {
		return nil, httpx.Errf(404, "媒体库里没有这个 strm")
	}

	data, name, err := s.subtitleSource(ctx, b.Source)
	if err != nil {
		slog.Warn("subtitle install: source not read", "mod", "subs", "id", id, "source", lastRunes(b.Source, 120), "err", err)
		return nil, err
	}
	ext := "ass"
	if base := name[strings.LastIndex(name, "/")+1:]; strings.Contains(base, ".") {
		ext = strings.ToLower(base[strings.LastIndex(base, ".")+1:])
	}
	if ext != "ass" && ext != "ssa" && ext != "srt" && ext != "vtt" {
		return nil, httpx.Errf(400, "不支持的字幕格式 .%s（要 ass / ssa / srt / vtt）", ext)
	}
	data = decodeSubtitle(data)

	remote := s.OL.RemoteOfStrm(ctx, strm)
	var offset *float64
	shifted, alignErr := false, ""
	if align && (ext == "ass" || ext == "ssa") && remote != "" {
		video, err := s.OL.SignURL(ctx, remote, false)
		if err == nil {
			offset, err = subsearch.Offset(ctx, video, data)
		}
		if err != nil {
			alignErr = err.Error()
			slog.Warn("subtitle install: timing not checked", "mod", "subs", "id", id, "video", remote, "err", err)
		} else if offset != nil && math.Abs(*offset) > 0.3 {
			data, shifted = subsearch.ShiftASS(data, *offset), true
		}
	}

	var dest string
	if b.Target == "115" {
		if remote == "" {
			return nil, httpx.Errf(404, "读不到 strm 指向的 115 文件")
		}
		dest = stemOf(remote) + "." + b.Lang + "." + ext
	} else {
		dest = strings.TrimSuffix(strm, ".strm") + "." + b.Lang + "." + ext
	}
	if err := s.OL.Put(ctx, dest, data); err != nil {
		slog.Warn("subtitle install: write failed", "mod", "subs", "id", id, "dest", dest, "err", err)
		return nil, &httpx.UpstreamError{Status: 502, Msg: "写入失败：" + err.Error()}
	}
	slog.Info("subtitle installed", "mod", "subs", "id", id, "dest", dest, "source", lastRunes(name, 80), "offset", offset, "shifted", shifted)

	out := map[string]any{"ok": true, "path": dest, "offset": offset, "shifted": shifted}
	if alignErr != "" {
		out["alignError"] = alignErr
	}
	// Emby lists a new external subtitle after a refresh of the item (same refresh as /v1/emby/item/{id}/refresh)
	if err := s.refreshItem(ctx, id, false); err != nil {
		slog.Warn("subtitle install: Emby refresh failed", "mod", "subs", "id", id, "err", err)
		out["refreshError"] = err.Error()
	}
	return out, nil
}

var subLink = regexp.MustCompile(`^url:https?://`)

// subtitleSource reads an install source; name carries the file name (its extension picks the format).
func (s *S) subtitleSource(ctx context.Context, src string) ([]byte, string, error) {
	switch {
	case subsearch.IsOnline(src):
		return s.Online.Fetch(ctx, src)
	case strings.HasPrefix(src, "file:"):
		f := src[5:]
		inside := strings.HasPrefix(f, s.Cfg.MediaRoot+"/") || strings.HasPrefix(f, s.Cfg.LibOLRoot+"/")
		if strings.Contains(f, "..") || !inside || !textSub(f) {
			return nil, "", httpx.Errf(400, "file 只能是 115 或媒体库里的字幕文件")
		}
		b, err := s.OL.Read(ctx, f, "")
		if err != nil {
			return nil, "", &httpx.UpstreamError{Status: 502, Msg: "取字幕失败：" + err.Error()}
		}
		return b, f, nil
	case subLink.MatchString(src):
		u := src[4:]
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			return nil, "", httpx.BadRequest("")
		}
		var b []byte
		if err := httpx.Do(ctx, nil, req, 60*time.Second, &b); err != nil {
			return nil, "", &httpx.UpstreamError{Status: 502, Msg: "下载字幕失败：" + err.Error()}
		}
		if len(b) > 5<<20 {
			return nil, "", httpx.Errf(413, "字幕大于 5MB")
		}
		return b, strings.SplitN(u, "?", 2)[0], nil
	}
	return nil, "", httpx.Errf(400, "source 要以 xunlei: / assrt: / sub_share: / file: / url:http(s):// 开头")
}
