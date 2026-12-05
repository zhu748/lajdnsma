package web

import (
	"embed"
	"io/fs"
	"net/http"
)

// templates 目录是 Vue 控制台（hajimiUI）构建产物 app/templates 的副本（index.html + assets/）。
// 同步命令：make -C lajdnsma-go ui（从 ../app/templates 复制）。
//
//go:embed all:templates
var templatesFS embed.FS

// EmbeddedFS 返回以 templates/ 为根的文件系统（根下直接是 index.html 与 assets/）。
func EmbeddedFS() http.FileSystem {
	sub, err := fs.Sub(templatesFS, "templates")
	if err != nil {
		panic(err)
	}
	return http.FS(sub)
}
