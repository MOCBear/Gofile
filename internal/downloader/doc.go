// Package downloader 实现 GoFile 的 HTTP/HTTPS 与 Magnet（BitTorrent）下载。
//
// 职责范围：
//   - 校验链接、保存路径、文件名、分片数与网络选择；
//   - HTTP 下载支持断点续传缓存、If-Range 校验、多连接分片与进度回调；
//   - BT 下载使用低内存配置的 anacrolix/torrent 客户端，下载到私有临时目录，
//     完成后再通过 fsstore 导入目标目录；
//   - 所有下载都受单任务字节上限（maxBytes）约束，成功后绝不覆盖同名目标。
//
// HTTP 续传与分片：
//   - 缓存位于 cacheDir，以请求链接、保存目录和文件名派生隔离键，记录 ETag、
//     Last-Modified、总长度和分段确认位置；
//   - 续传使用 Range 与 If-Range，若远端校验器变化、区间非法或响应不一致，
//     会丢弃旧缓存并安全重来，绝不混用不同版本的数据；
//   - 多连接要求响应提供总长度与强校验器，各分片按动态区间领取，
//     通过 WriteAt 写入同一缓存文件，不把文件内容整体放入内存。
//
// 网络与安全：
//   - 直连下载不继承 HTTP_PROXY 等环境变量，手动代理或订阅节点由 downloadnet 连接提供；
//   - 重定向只允许 http/https 且不接收内嵌账号；
//   - BT 在代理模式下仅支持 SOCKS5，并关闭直连、DHT、uTP、传入连接与 UDP Tracker；
//   - 文件名从 Content-Disposition 或 URL 派生时会清洗控制字符与路径分隔符，
//     并通过 Validate 再次检查，防止路径穿越。
//
// 取消：所有网络读写、分片循环与 BT 元数据/文件等待都监听 context，
// 取消后保留可续传的 HTTP 缓存，BT 临时目录由 defer 清理。
package downloader
