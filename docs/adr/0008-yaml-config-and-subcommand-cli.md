# 使用 YAML 配置、子命令 CLI 并新增 Go 版 Dockerfile

- **配置**：采用 YAML 配置文件（仓库提供 `config.example.yaml`）管理饭否凭证、可选反代地址（映射 `fango` 的 `WithBaseURL` / `WithSignatureBaseURL`）、SQLite 路径、抓取与发图节奏以及打分阈值；敏感凭证支持通过环境变量覆盖。
- **CLI 入口**：单一二进制 `cmd/fanbot`，通过子命令选择具体机器人（本期为 `fanbot jandan-pic -config config.yaml`），并支持 `-dry-run` 模式以便联调验证；后续迁移其他机器人时新增子命令即可。
- **OAuth 授权**：默认直接使用已有的 `access_token` / `access_secret`，本期不内置交互式 OAuth 换取流程。
- **容器构建**：新增独立的 Go 多阶段构建镜像文件 `Dockerfile.v2`，保留原 Python `Dockerfile` 不动。

## Considered Options

- 为每个机器人建独立的 `cmd/<bot>` 二进制。多 bot 并存时构建与发布入口分散。
- 纯环境变量配置。配置项较多（抓取间隔、翻页延迟、条目间隔、图间隔、阈值、反代等），纯环境变量不利于阅读和维护。
- 内置 `fanbot auth` 交互式 OAuth 子命令。用户已有 token，当前属于额外复杂度，后续按需再补。
