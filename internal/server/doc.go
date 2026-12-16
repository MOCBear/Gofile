// Package server 提供 GoFile 的 HTTP 服务与 REST API 路由。
//
// 入口 Server.ServeHTTP 在分发前统一执行：
//   - 安全响应头（CSP、nosniff、Referrer-Policy、Permissions-Policy）；
//   - Host 白名单校验，防止 DNS rebinding；
//   - Origin/Sec-Fetch-Site 同源校验，写请求还需自定义请求头与 JSON Content-Type，
//     降低跨站请求伪造风险；
//   - 可选 Bearer Token（非回环监听强制要求），仅 /api/health 免鉴权；
//   - 请求 panic 恢复与带 request ID 的访问日志。
//
// Server 聚合本地文件、归档、任务、下载、远程位置、MySQL、设置、外观、凭据与
// 代理核心等子系统；各 handleXxx 方法只做参数校验与响应编排，业务逻辑放在对应内部包中。
// MySQL 请求额外受全局并发信号量限制，设置中的功能开关在服务层再次检查。
//
// 路由与静态文件：/api/* 为 JSON 接口（下载/预览等少数接口直接返回文件内容），
// 其余路径由 go:embed 内嵌的前端静态资源提供。错误通过 writeError 统一映射为
// 对外安全的错误信息，内部细节只写入日志。
package server
