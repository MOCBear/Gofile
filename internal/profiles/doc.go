// Package profiles 持久化“可重新连接的远程位置”配置（远程文件与 MySQL）。
//
// 存储格式为带版本号的 JSON（当前 version=1），默认写入
// <配置目录>/GoFile/profiles.json，权限 0600，通过同目录临时文件 + fsync + rename
// 原子替换。每条记录包含类型、ID、可选 SecretRef 与不含秘密的 Config JSON。
//
// 安全约束：
//   - Add 和加载时都会调用 validateRecord，递归拒绝 password、privateKey、
//     proxyUrl、raw、secret 等秘密字段；
//   - 秘密本身只通过 SecretRef 引用 secrets 包中的钥匙串条目；
//   - 读取时限制文件大小（2 MiB）、拒绝未知字段和尾随内容，
//     防止损坏或注入的配置静默改变行为。
//
// 一致性：Add/Delete 先在内存修改，写入磁盘失败时回滚内存状态；
// Store 用 RWMutex 保护记录表。空路径表示只使用内存存储（用于测试或降级）。
package profiles
