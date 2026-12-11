// Package web 内嵌前端构建产物。
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:webdist
var assets embed.FS

// Assets 返回前端静态资源根目录。构建前为空目录也能编译。
func Assets() fs.FS {
	sub, err := fs.Sub(assets, "webdist")
	if err != nil {
		return nil
	}
	return sub
}
