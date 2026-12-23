# CodexFix

**仅限 YlsCode**。给 Codex 桌面端用的本地代理，支持 Windows x64、Apple 芯片和 Intel Mac。普通对话直接转发，独立搜索缺失时，用当前模型的 `web_search` 补上

[下载安装包](https://github.com/numakkiyu/CodexFix/releases/latest) · [安装和回退](docs/install.md) · [交给 Codex 配置](docs/for-codex.md) · [原理和限制](docs/how-it-works.md)

## 接入

1. 先确认 Codex 已能用自己的 YlsCode 专用密钥正常对话。解压后，Windows 运行 `CodexFix.exe`，Mac 在解压目录执行 `./CodexFix`。保持窗口打开
2. 打开 [本机后台](http://127.0.0.1:17862/)。确认服务在线后，备份 Codex 的 `config.toml`，在原 YlsCode 提供商下只改 `base_url`

```toml
base_url = "http://127.0.0.1:17861/v1"
```

3. 如果要用 Codex 独立搜索，先看[搜索配置](docs/install.md#search)。已验证的桌面版本需要顶层 `web_search = "live"`，原 YlsCode 提供商的 `name = "OpenAI"`。保留原提供商 ID 和密钥，不要修改内置 OpenAI 提供商
4. 保存工作，重新打开 Codex，用新聊天发一条消息。在后台看到 `/v1/responses` 成功就接通了

**是否安装服务、改名或修改任何配置，由用户决定。** 代理不需要再填密钥。请求内容和 YlsCode 凭据会发往 `https://code.ylsagi.com/codex`，请勿使用 ChatGPT 登录令牌或 OpenAI 项目密钥

社区项目，与 OpenAI 和 YlsCode 无官方隶属关系 · [MIT](LICENSE)
