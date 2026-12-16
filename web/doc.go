// Package web 通过 go:embed 内嵌 GoFile 的前端静态资源。
//
// index.html、app.js、appearance.js、styles.css、database.js、settings.js 与默认
// favicon.svg 在编译时打包进可执行文件，
// 运行时无需 Node.js、前端构建步骤或单独部署静态服务器。
// FS 返回只读 fs.FS，供 server 的静态文件路由使用。
package web
