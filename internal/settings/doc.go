// Package settings 管理 GoFile 的非敏感服务端设置。
//
// Settings 包含 MySQL 功能开关、写/分析开关、页大小、查询超时、连接数、
// 分析样本量、完整订阅核心开关与钥匙串开关。Defaults 给出安全默认值，
// Validate 约束页大小 10–200、超时 5–120 秒、连接数 1–4、样本量 100–5000。
//
// Manager 是并发安全的：Get 读取快照，Update 先校验再写入。设置文件默认
// <配置目录>/GoFile/settings.json，使用 0600 临时文件 + fsync + rename 原子替换；
// 加载时对损坏文件恢复默认值并返回错误供启动日志记录，不阻止服务启动。
// 敏感凭据不属于本包，应交给 secrets 包保存到钥匙串。
package settings
