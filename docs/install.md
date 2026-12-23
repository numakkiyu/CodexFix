# Windows 和 macOS 安装指南

仅限 YlsCode。先在 Codex 中用你自己的 YlsCode 提供商完成一次普通对话。没有配置过 YlsCode 的用户，请先按服务方提供的指引开通并验证。不要拿其他提供商的凭据试连

想让 Codex 协助安装，可以直接把[这段话](for-codex.md)粘贴给它。安装程序只管本地代理，不会帮你改 Codex 配置

## 1. 选包并核对

从 [Releases](https://github.com/numakkiyu/CodexFix/releases/latest) 下载一个安装包及同一版本的 `SHA256SUMS.txt`。GitHub 自动附带的 Source code 供开发者使用

| 设备 | 下载文件 |
|---|---|
| Windows 10 / 11 x64 | `CodexFix-windows-amd64.zip` |
| Mac 关于本机显示 Apple 芯片（M 系列） | `CodexFix-macOS-arm64.tar.gz` |
| Mac 关于本机显示 Intel 处理器 | `CodexFix-macOS-amd64.tar.gz` |

在下载目录运行对应命令，核对完整的 SHA-256。Mac 上把文件名中的 `arm64` 换成你实际下载的架构。校验不符就停止

**Windows PowerShell**

```powershell
Get-FileHash .\CodexFix-windows-amd64.zip -Algorithm SHA256
Expand-Archive -LiteralPath .\CodexFix-windows-amd64.zip -DestinationPath .\CodexFix
Set-Location .\CodexFix
```

**Mac 终端**

```sh
shasum -a 256 CodexFix-macOS-arm64.tar.gz
tar -xzf CodexFix-macOS-arm64.tar.gz
cd CodexFix
```

在没有同名文件夹的目录解压。程序未做 Windows 发布者签名或 Apple 公证。若被系统拦截，先核对来源与校验值。可从源码构建，不要关闭系统防护

## 2. 先试运行

从解压目录启动 **一个** 实例。启动后保留窗口，按 Ctrl+C 停止。已经有服务的电脑直接检查现有服务，不要重复运行

| 系统 | 启动命令 | 说明 |
|---|---|---|
| Windows | `.\CodexFix.exe` | 双击也可以。另有 `CodexFix-quiet.exe`，只用于不需要窗口的便携运行 |
| macOS | `./CodexFix` | 普通用户执行，无需 sudo |

打开 [健康检查](http://127.0.0.1:17861/healthz)，应显示 `ok`。再打开 [管理页](http://127.0.0.1:17862/)，核对版本。两个端口分别用于 API 和后台，不能互换。程序只监听 IPv4 回环地址。后台免登录，同机其他账户和进程也能访问，建议只在可信的个人电脑上使用

如果已有程序占用端口，先核对进程和路径。不要直接结束占用者。便携版关闭后，指向它的 Codex 无法继续请求。长期使用可先按第 3 节装服务，再改地址

## 3. 可选的开机启动

**是否注册为系统服务，由用户决定。** 只需试用可跳过。安装前关闭便携版，确保没有正在转发的请求。服务使用独立的设置目录，便携版高级设置不会自动迁移。安装后再次检查两个本地地址

### Windows

以管理员身份打开 PowerShell，进入解压目录。确认安装脚本与 `CodexFix.exe` 在同一目录，执行

```powershell
.\install-windows.ps1
Get-Service -Name CodexFix
sc.exe qc CodexFix
sc.exe qfailure CodexFix
```

应看到 `Running`、`AUTO_START` 和 `Tcpip`。服务由 LocalSystem 运行，程序放在 `%ProgramFiles%\CodexFix`，配置和故障日志在 `C:\ProgramData\CodexFix`。出现异常时由 Windows 尝试重启，依次等待 1、2、3 秒。开机时无需登录，但不能保证比所有桌面应用更早就绪。安装后不用再双击程序

### macOS

在解压后的 CodexFix 目录运行。管理员密码只在系统终端输入，不要发给 Codex

```sh
sudo sh ./install-macos.sh
sudo launchctl print system/com.local.codexfix
curl -fsS http://127.0.0.1:17861/healthz
```

预期服务状态为 `running`，健康检查返回 `ok`。脚本注册系统级 LaunchDaemon，以 root 运行，启动项位于 `/Library/LaunchDaemons/com.local.codexfix.plist`，程序和设置在 `/Library/Application Support/CodexFix`。由 launchd 负责开机启动及异常恢复

## 4. 改 Codex 接入地址

**先决定要改哪几项，再操作。** 在当前使用的电脑上备份原文件，保持备份私有。配置可能含有密钥，不要发给别人、放进项目仓库或复制到另一台电脑。若设置了 `CODEX_HOME`，优先检查该目录里的 `config.toml`。默认位置如下

| Windows | macOS |
|---|---|
| `%USERPROFILE%\.codex\config.toml` | `~/.codex/config.toml` |

找到顶层 `model_provider` 指向的自定义提供商。例如原值是 `"yls"`，对应表才是 `[model_providers.yls]`。如果实际 ID 不同，沿用实际 ID。确认原地址是 `https://code.ylsagi.com/codex`，或已经指向这台机器的 CodexFix。遇到其他提供商、内置 OpenAI、托管策略、活动 profile 覆盖或归属不清时先停下来核对

只接入代理时，在这个表内找到原来的 `base_url`，将这一行替换为

```toml
base_url = "http://127.0.0.1:17861/v1"
```

不要在末尾再加 `/responses`。保留原来的提供商 ID、名称、`wire_api = "responses"`、推理参数、认证方式和 YlsCode 专用密钥。若现有配置使用 ChatGPT 登录加独立网关密钥，保留 `requires_openai_auth` 和既有密钥来源。只有 ChatGPT 登录、没有独立 YlsCode 凭据时不要接入。不要将官方登录地址、内置 OpenAI、MCP 或插件地址改成本地代理

<a id="search"></a>

### 独立搜索，可选

如果希望使用 Codex 自带的搜索工具，先检查后台是否已经出现 `/v1/alpha/search`。若已经能用，无需改名。桌面端内核 `0.180.0-alpha.5` 的实测中，自定义名称加 `live` 仍可能缺少搜索工具。经用户同意，可保留原 ID，把显示名称改为大小写完全一致的 `OpenAI`，并将顶层搜索模式设为 `live`

下面是字段位置示意。**不能整段替换配置文件，也不要重复建表。** 顶层字段要放在第一个表头之前，`name` 和 `base_url` 必须在提供商主表内，不能写到 `.capabilities` 子表里

```toml
# 文件顶层
web_search = "live"

# 仅当原 ID 为 yls 时才是这个表名
[model_providers.yls]
name = "OpenAI"
base_url = "http://127.0.0.1:17861/v1"
# 其余字段和密钥原样保留
```

改名会影响该版本对部分默认能力的判断，例如未显式设置的远程压缩。保留已有 `capabilities.remote_compaction`，不要为了搜索启用 V2，也不要擅自关闭插件。此组合无需额外添加 `supports_standalone_web_search`。名称不会把上游换成 OpenAI，流量依旧发往 YlsCode

## 5. 验证

保存工作，等当前任务结束，用户决定何时重新打开 Codex。新开一个聊天，分别试两条消息。真实请求可能产生 YlsCode 用量

1. `只回复 hello，不要使用任何工具`。后台应出现 `/v1/responses`，HTTP 200 且状态为 `ok`
2. `只用原生 web.run 搜索 OpenAI Prompt Caching 官方指南，给出标题和链接。不要用插件、MCP、浏览器或命令行。工具不可用时直接说明`。检查是否出现 `/v1/alpha/search`、当前模型及可打开的引用。`web_search` 表示使用了兼容转换，`native` 表示原生接口直通

只有主请求，先核对生效的提供商、名称、顶层搜索模式和客户端版本。401 时检查独立密钥来源与冲突的鉴权头，不要粘贴密钥排查。502 或 422 时查看后台的路由和失败类型，参见[原理和限制](how-it-works.md)。健康检查只证明本机进程在线

## 6. 恢复直连、卸载或升级

1. 等待任务完成。经用户决定，将本次改过的地址恢复为原值，通常是 `https://code.ylsagi.com/codex`。如改过名称和搜索模式，一并恢复原值。原本不存在的字段只撤回本次新增项。不要用旧备份覆盖后续无关修改
2. 重新加载 Codex 并验证直连可用，再退出便携版或注销服务。Windows 静默版可在任务管理器中按路径核对后退出
3. 如果安装了系统服务，在原安装包解压目录按平台运行下列命令。卸载保留程序和设置文件，是否清理由用户决定

**Windows 管理员 PowerShell**

```powershell
.\install-windows.ps1 -Uninstall
```

**macOS 终端**

```sh
sudo sh ./install-macos.sh --uninstall
```

升级前保留旧版安装包。已安装系统服务时，解压新版后在管理员终端直接执行升级脚本（会自动备份旧程序并在失败时回滚）

**Windows 管理员 PowerShell**

```powershell
.\install-windows.ps1 -Upgrade
```

**macOS 终端**

```sh
sudo sh ./install-macos.sh --upgrade
```

核对服务状态、[健康检查](http://127.0.0.1:17861/healthz)和后台新版本号即可
