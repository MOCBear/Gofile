// Package tasks 提供有界、可取消的后台任务队列。
//
// 任务生命周期为 queued -> running -> succeeded / failed / cancelled。
// Manager 用互斥锁保护任务表与队列，运行槽位满时 FIFO 排队；队列等待数量
// 也有上限（默认 32），超过时 Enqueue 返回 ErrTooMany，避免慢任务无限堆积。
//
// 调度模型：
//   - Enqueue 用于复制、压缩、解压、下载等耗时操作，创建独立 context 后入队；
//   - New 为需要立即占用运行槽位的调用方使用，槽位不足时直接拒绝；
//   - scheduleLocked 在锁内启动 goroutine，run 结束后通过 Finish 归还槽位并继续调度；
//   - Cancel 可取消排队或运行中的任务，运行中的任务依赖操作函数检查 context；
//   - Finish 会清理运行中的 context/ cancellation/回调引用，并按更新时间淘汰
//     超过 maxFinished 的终态任务，只保留最近的记录。
//
// 进度回调 Update 只更新运行中任务的消息（截断到 512 个 rune）和 0–100 的进度。
// List 返回按创建时间倒序的快照，Get 返回值拷贝，调用方无需持有任务内部指针。
package tasks
