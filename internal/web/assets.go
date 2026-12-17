package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed assets/*
var embeddedAssets embed.FS

var assetsHandler = func() http.Handler {
	sub, err := fs.Sub(embeddedAssets, "assets")
	if err != nil {
		panic(err)
	}
	return http.StripPrefix("/admin/assets/", http.FileServer(http.FS(sub)))
}()

// AssetsHandler serves embedded admin JS/CSS runtime assets under /admin/assets/.
func AssetsHandler() http.Handler {
	return assetsHandler
}
