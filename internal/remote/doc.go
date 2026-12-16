// Package remote 实现 WebDAV、SMB2/3、FTP 与 SFTP 远程文件访问。
//
// 职责范围：
//   - 通过统一 backend 接口提供 List/Open/Write/Mkdir/Delete/Rename/Close；
//   - Manager 管理连接数量上限（默认由启动参数控制）、随机/指定的连接 ID 和
//     连接级安全说明（明文/加密/TLS 状态）；
//   - 各协议后端把远端路径规范化为根内路径，拒绝 NUL、绝对路径与 ".." 段，
//     防止通过远端返回的名字或用户输入跳出配置的远程根目录。
//
// 安全说明：
//   - WebDAV 地址不支持 user:pass@host 形式，避免账号被写入 profiles.json；
//     账号只能通过独立字段填写，密码在保存配置前由服务层迁移到钥匙串；
//   - FTP 为明文协议，界面会提示风险；SFTP 支持密码/私钥与 known_hosts 主机校验；
//   - SMB 使用经过 GoFile 最小安全补丁的 go-smb2 客户端（internal/smb2）。
//
// 并发：Manager 的锁保护连接表和 CredentialStorage 的并发读写；每个 Connection
// 另有独立互斥锁，List/Write/Mkdir/Delete/Rename/Close 以及 Open 返回的整段读取流
// 都在该锁下串行执行，避免底层协议客户端（尤其 FTP）被并发使用。不同连接之间
// 仍可并行操作。
package remote
