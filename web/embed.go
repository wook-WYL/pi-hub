// Package web embeds the frontend static assets into pc-server,
// so the PC side ships as a single binary with no runtime files.
package web

import "embed"

// FS contains index.html, style.css, app.js and vendor/ (xterm.js).
//
//go:embed index.html style.css app.js vendor
var FS embed.FS
