// Package secrets 管理需要保密的值（密码、私钥、代理 URL、订阅原文）。
//
// Service 优先把值写入系统钥匙串（macOS Keychain、Linux Secret Service、
// Windows Credential Manager 等），在钥匙串被禁用、不可用或写入失败时
// 退化为当前进程内的内存后端。Put 返回引用名与实际存储位置
// （StorageKeyring 或 StorageMemory）；引用名只包含类型和随机十六进制串，
// 不包含秘密本身。Get 先查钥匙串再查内存；Delete 会同时尝试清理两处。
//
// 设计约束：
//   - 内存后端不持久化，进程退出后即丢失，调用方需要据此提示用户重新录入；
//   - 配置文件中只能保存 SecretRef，不能保存秘密原文（profiles 包会二次校验）；
//   - 钥匙串后端是系统调用，可能阻塞或失败，上层调用应处理错误并在合适时机降级。
package secrets
