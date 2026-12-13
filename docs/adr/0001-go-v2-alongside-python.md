# Go v2 与旧 Python 代码在仓库根目录并存

`v2` 分支作为 `fanbot` 的 Go 重写起点，在仓库根目录放置 Go 模块（`go.mod`、`cmd/`、`internal/`），结构上为后续迁移其他机器人留出边界，本阶段只实现煎蛋无聊图机器人。

原有 Python 代码在 `v2` 分支中保留不动，待 Go 版本稳定后再决定清理。

## Considered Options

- 清空旧 Python 代码，只保留 Go 实现。回滚或对照旧逻辑不方便。
- 单独放进 `jandan-pic/` 子目录并独立模块。后续迁移其他 bot 时还要二次重组目录和模块路径。
