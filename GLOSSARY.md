# Fanbot

这个仓库里的核心领域术语。饭否侧沿用 `fango` 的术语，煎蛋与调度侧在此统一定义，代码命名与文档保持一致。

## Language

### 饭否侧（沿用 fango）

**Status**:
饭否上的一条消息。
_Avoid_: tweet, post, weibo, 微博

**Photo**:
附在 **Status** 上的图片。
_Avoid_: image, attachment

### 煎蛋侧

**Entry**:
煎蛋无聊图版块上的一条投稿记录，由唯一的数字 ID（如 `6261435`）标识，包含文字内容、**OO** / **XX** 票数以及 1 到多张 **Picture**。它是打分、排队和条目间发图节流的基本单位。
_Avoid_: comment, post, item, row

**Picture**:
隶属于某条 **Entry** 的单张图片，带在条目内的序号（`1..N`）和原始图片 URL。它是下载、尺寸校验、去重与崩溃续发的基本单位。
_Avoid_: img, media

**OO / XX**:
煎蛋上的正向赞数（`vote_positive`）与负向踩数（`vote_negative`）。
_Avoid_: likes, dislikes, upvotes, downvotes

**Scorer**:
根据 **Entry** 的指标（当前为 **OO** / **XX**）判断该条目是否达到入池门槛，并计算用于批次精选排序的数值分数（当前为 `OO - XX * xx_weight`）的策略接口。
_Avoid_: filter, validator

### 调度与存储侧

**Crawler**:
按抓取周期慢速翻页抓取煎蛋无聊图、解析 **Entry**、调用 **Scorer** 并将达标条目写入候选池（同时刷新未发条目的最新 **OO** / **XX** 与分数）的组件。
_Avoid_: spider, fetcher

**Publish Slot**:
每日固定时刻表（`publish_times`，基于配置时区）中的一个定时发图档期。
_Avoid_: tick, cron, trigger

**Batch**:
在单个 **Publish Slot** 触发时，从候选池按分数精选出的最多 `batch_size` 条 **Entry** 组成的集中发送单元。
_Avoid_: group, chunk, digest

**Publisher**:
按 **Publish Slot** 定时触发，先淘汰超期候选，再从候选池精选一个 **Batch** 按批内间隔集中下载 **Picture** 并通过 `fango` 发布 **Status** 的组件。
_Avoid_: sender, poster, worker
