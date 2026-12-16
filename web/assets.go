package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js styles.css database.js settings.js appearance.js favicon.svg
var assets embed.FS

// FS 返回内嵌的前端静态资源文件系统（只读）。
// server 用 http.FileServer(http.FS(static)) 提供页面与脚本。
func FS() fs.FS { return assets }
