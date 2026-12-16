// Package model 定义跨包共享的轻量数据传输结构。
//
// Entry 表示本地或远程目录中的一个条目（名称、相对路径、目录标记、大小、
// 修改时间、MIME 类型与符号链接标记），JSON 字段与前端列表接口保持一致。
// RemoteInfo 描述一个已连接或已保存的远程位置/MySQL 连接（协议、根路径、
// 安全状态、能力列表、连接状态与凭据存储位置）。
//
// 本包不包含行为逻辑，避免 fsstore、remote、mysqlstore 与 server 之间产生循环依赖。
package model
