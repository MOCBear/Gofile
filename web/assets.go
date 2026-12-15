package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js styles.css database.js settings.js
var assets embed.FS

func FS() fs.FS { return assets }
