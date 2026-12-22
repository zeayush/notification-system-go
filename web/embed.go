// Package web holds the static files the API serves: the web push demo page
// (PLAN §24.6). They are embedded, so the binary is the whole deployment.
package web

import (
	"embed"
	"io/fs"
)

//go:embed demo/index.html demo/app.js demo/sw.js
var demo embed.FS

// Demo returns the demo page's files (index.html, app.js, sw.js) at its root.
func Demo() fs.FS {
	sub, err := fs.Sub(demo, "demo")
	if err != nil {
		panic(err) // unreachable: "demo" is a valid path and embedded above
	}
	return sub
}
