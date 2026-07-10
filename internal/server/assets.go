package server

import "embed"

//go:embed web/index.html
var assets embed.FS
