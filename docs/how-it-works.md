# 请求怎么走

仅限 YlsCode。CodexFix 运行在本机，固定上游为 `https://code.ylsagi.com/codex`。本机只负责转发和少量兼容处理，模型推理由上游提供

```text
Codex → 127.0.0.1:17861/v1/responses    → YlsCode /codex/responses
      → 127.0.0.1:17861/v1/alpha/search → YlsCode /codex/alpha/search
                                         ↳ 404 时用同模型 /codex/responses + web_search
浏览器 → 127.0.0.1:17862                 → 本机状态与策略
```

## 普通对话

标准 Responses 和 Codex Lite 默认保留请求体、模型、推理设置、工具顺序、历史、缓存键和已加密内容。SSE 逐块转发。代理筛选协议头，不支持 WebSocket。其他符合路径规则的 HTTP 请求映射到固定上游，接口是否实现由上游决定

Codex 保管自己的凭据。代理按请求取一个 YlsCode Bearer 或 X-Api-Key，不读取 Codex 的配置文件或账号库。它会过滤 Cookie、账号标识等头，并拦截重复鉴权与部分可辨认的登录令牌，但不能仅凭格式判定所有密钥的来源。请先确认选中的提供商属于 YlsCode

保留 ChatGPT 登录时，独立提供商凭据优先，详见 [OpenAI 认证说明](https://learn.chatgpt.com/docs/auth#alternative-model-providers)。不要用 ChatGPT 登录令牌来做第三方推理认证。语音、插件、MCP 和登录可能另走网络路径，详见[官方网关说明](https://learn.chatgpt.com/docs/enterprise/connect-to-a-gateway)

## 搜索

先由 Codex 注册搜索工具并发起请求。`live` 选择搜索模式。部分客户端还会检查提供商能力。`0.180.0-alpha.5` 的[工具注册代码](https://github.com/openai/codex/blob/rust-v0.180.0-alpha.5/codex-rs/ext/web-search/src/extension.rs#L56-L63)和[名称判断](https://github.com/openai/codex/blob/rust-v0.180.0-alpha.5/codex-rs/model-provider-info/src/lib.rs#L727-L729)解释了为什么改名有时有效。这个行为可能随版本变化

默认先试原生接口。确认 404 后，代理在进程内记住兼容状态 12 小时，到期后随下一次请求复查。也可在后台点“下次请求复查”。兼容模式沿用请求模型，单独构造标准 Responses 搜索，核对动作、模型和引用。无需搜索插件。多组不同域名限制可能产生多次计费请求，最多四组

普通查询、打开网页和页内查找有兼容处理。时间范围和行号仅作近似提示。无法验证目标页面、缺少可靠引用、过滤条件不能保留或动作不支持时会报错。图片、金融、天气、PDF 截图等不保证可用。不能把 HTTP 200 当作全部官方功能等价的证明

## 缓存和诊断

后台按任务统计。命中率等于有有效用量记录的缓存输入 token 总和除以对应输入 token 总和。未报告用量的请求不计入。工具、指令、缓存键、历史和压缩边界变化会影响复用。代理用进程内带密钥的摘要比较前缀。并发或捕获上限可能使诊断不完整。实际路由和费用以 YlsCode 为准，无法承诺命中率

| 后台选项 | 默认值 | 含义 |
|---|---|---|
| 独立搜索 | 自动 | 原生优先，缺接口时补偿 |
| 辅助 Luna | 自动 | 已识别的无工具标题或记忆任务使用 `gpt-6.1-luna` 且上游明确报告模型缺失时，才尝试 `gpt-6.1-terra`。不替换主模型 |
| 标题任务缓存 | 关闭 | 开启后只给可识别且缺少缓存键的标题任务补键，不能触发桌面端生成标题 |
| 严格保留 30m TTL | 关闭 | 关闭时，符合条件的流式请求在生成前收到明确的不支持错误，才会移去该选项再试一次。开启后原样返回错误 |

远程压缩 V2 由客户端决定。代理保留相应触发项和加密历史，不主动开启。遇到长对话续接问题时不要删除加密项或改写会话数据库。桌面端若在发送标题请求前已失败，代理无法接管这次标题生成

## 数据边界

- 普通模型请求中的对话、代码、工具结果、附件及 YlsCode 专用密钥会送达 YlsCode。只在允许这些数据经过该服务时使用
- 管理页没有登录。只监听本机地址，同机其他进程仍能查看统计和调整策略。不要映射端口或暴露到局域网
- 最近 100 条请求的统计留在内存。部分请求体、媒体历史和来源引用为处理请求暂存在内存，服务重启后清空。高级设置保存为 `settings.json`。服务故障日志 `service.log` 仅写时间、版本和固定分类，约 64 KiB 轮换，保留一份旧文件
- 便携版设置通常在 Windows 的 `%APPDATA%\CodexFix\portable` 或 Mac 的 `~/Library/Application Support/CodexFix/portable`。服务版位置见[安装指南](install.md)。切换模式前不要擅自复制设置

## 可选的视频助手

需要可信的 FFmpeg 和 FFprobe，安装包不含这两个工具。只处理有权提交给网关的本地文件。先运行代理，在另一个普通用户终端进入解压目录，按平台执行一条命令

```powershell
.\CodexFix.exe video ".\sample.mp4"
```

```sh
./CodexFix video "./sample.mp4"
```

把助手打印的 `[[cfvideo:…]]` 标记放在新聊天首问的开头，后面接问题。不要公开这个标记。保持助手运行，同线程可以继续追问。Ctrl+C 结束。服务不会按远端给出的路径打开文件，助手按需解码并提交帧和音轨。音轨按 16 kHz 单声道 WAV 发送。每次读取最多 60 秒、48 帧。复杂裁切、同轮混合工具调用和压缩后续接未完全支持

## 从源码构建

安装 Go 1.23.4 或兼容新版和 Python 3。进入仓库根目录运行 `python build.py`，Mac 可用 `python3 build.py`。构建脚本验证依赖、运行测试和静态检查，然后生成 `dist`。测试使用本机模拟上游，不需要个人凭据。运行发行版不需要 Go 或 Python

Windows x64 已验证系统服务、异常恢复和实际转发。Mac 两种架构已交叉编译并检查包结构，尚未完成 Mac 真机验收
