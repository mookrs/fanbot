# 增加 `fanbot auth` 子命令以交互换取 Access Token

对 ADR 0008 中「暂不内置 OAuth 授权流程」的补充演进：在 `cmd/fanbot` 中增加 `auth` 子命令，直接复用 `fango.NewAuth` 完成 OAuth 1.0a 浏览器授权流程（`RequestToken` -> `AuthorizeURL` / `MobileAuthorizeURL` -> `AccessToken`）。

- 从 `-config` 指定的 YAML 配置文件（及环境变量覆盖）读取 `consumer_key` 与 `consumer_secret`，无需提前填写 `access_token`。
- 兼容饭否无 PIN 授权场景：输入为空直接回车时省略 `oauth_verifier`。
- 默认打印获取到的 `access_token` / `access_secret`（并尝试调用 `VerifyCredentials` 回显授权账号）；传入 `-write` 时通过 YAML AST 原位回写配置文件并保留原有注释与其他字段。

## Considered Options

- 继续要求用户手动通过外部脚本换取 token。当旧 token 丢失时体验割裂，而 `fango.NewAuth` 已完整封装签名与换取逻辑，内置子命令成本很低。
