// Package web embeds the built web UI (web/dist, produced by `npm run build`; committed so `go build`
// works without node). internal/web serves it.
package web

import "embed"

//go:embed all:dist
var Dist embed.FS
