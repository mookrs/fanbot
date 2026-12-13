# 使用纯 Go SQLite 存储并按条目 ID 与规范化图片 URL 双重去重

状态与历史使用单一 SQLite 数据库文件，驱动选用纯 Go 实现的 `modernc.org/sqlite`（零 CGO，便于交叉编译与精简镜像）。直接启用全新库表，不兼容或迁移旧版 `jandan_pic.db` 的 `pictrue` 表。

核心表结构分为 `entries` 与 `pictures`：

- `entries`：记录 **Entry** ID（唯一键）、文本、OO/XX、状态与入队时间，承担 FIFO 队列与条目去重。
- `pictures`：记录隶属的 Entry ID、序号、原始 URL、规范化去重键、发送状态、饭否 `status_id` 与重试次数，承担单图崩溃续发与历史记录。

图片去重除 Entry ID 唯一外，还对图片 URL 做规范化（统一协议、去除 `/mw600/` 与 `/large/` 等尺寸路径差异）后去重，避免不同蛋友重复搬运同一张图床图片。若一条新 Entry 的所有图片都已发过，则不再入队。

## Considered Options

- 使用 `mattn/go-sqlite3`。依赖 CGO，交叉编译和容器构建更重。
- 使用 JSON/文本文件记录已发 ID 列表。并发读写、崩溃原子性和队列状态管理都较脆弱。
- 仅按 Entry ID 去重。无法拦住不同条目贴同一张图床链接的重复搬运。
