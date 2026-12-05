# 部署与配置

本页是安装、配置、飞书应用权限、常驻服务、升级与恢复的操作说明。对话与会话行为以[对话行为](conversation-contract.md)为准，模块与并发模型见[架构](architecture.md)。

Linux、macOS 和 Windows 运行同一个 Go 服务。部署只需网关二进制、Git 和项目选用的原生 CLI；Windows 使用 Git for Windows。协议测试固定使用 Claude Code 2.1.321，升级 CLI 后须重新验收。内置 `daemon` 管理仅支持 Linux／Windows；macOS 使用前台 `run` 或自行配置服务管理。

下文命令以源码构建的 `./bin/feishu-bot` 为例；使用发布包时换成解压目录中的 `./feishu-bot`，Windows 对应 `.\feishu-bot.exe` 或 `.\bin\feishu-bot.exe`。

## 获取程序

### 发布包安装

从 [GitHub Releases](https://github.com/sean2077/feishu-bot/releases) 选择目标 Go 版本，下载与本机匹配的便携压缩包或安装包，以及同一版本的 `SHA256SUMS.txt`。Linux、macOS 分别提供 amd64／arm64，Windows 提供 amd64；macOS Intel 选择 `darwin-amd64`，Apple Silicon 选择 `darwin-arm64`。Windows MSI 只提供 amd64，Linux deb 提供 amd64／arm64。完整产物命名见[版本发布](releasing.md#发布产物)。`v0.2.0` 及更早的通用 ZIP 是旧 TypeScript 版本，升级见 [Go 迁移](go-migration.md)。

执行与平台对应的命令，核对结果与 `SHA256SUMS.txt` 中该文件一行的 SHA-256 一致。`vX.Y.Z` 是版本占位符，替换成实际下载版本：

```sh
# Linux 示例
sha256sum feishu-bot-vX.Y.Z-linux-amd64.tar.gz
# macOS Apple Silicon 示例
shasum -a 256 feishu-bot-vX.Y.Z-darwin-arm64.tar.gz
```

Windows PowerShell：

```powershell
Get-FileHash -Algorithm SHA256 .\feishu-bot-vX.Y.Z-windows-amd64.zip
```

校验后解压并进入包内同名目录。以 macOS Apple Silicon 为例：

```sh
tar -xzf feishu-bot-vX.Y.Z-darwin-arm64.tar.gz
cd feishu-bot-vX.Y.Z-darwin-arm64
./feishu-bot --version
```

Windows 解压 ZIP 后使用 `.\feishu-bot.exe`。包内 `INSTALL.md` 给出该版本的安装入口，`BUILDINFO.json` 记录 tag、提交和目标平台；`config.example.json` 是参考模板，实际配置由 `init` 生成（见[配置文件与凭据](#配置文件与凭据)）。配置、凭据、状态库、会话历史和日志应放在固定部署目录，不放在带版本号的解压目录中；升级时只更换已核对的二进制（见[升级与回滚](#升级与回滚)）。

macOS 产物未提供 Developer ID 签名或 Apple 公证。若首次运行被系统阻止，在确认下载来自本仓库且 SHA-256 一致后，按 [Apple 的按程序放行说明](https://support.apple.com/en-us/102445)在“系统设置 → 隐私与安全性”中对这个程序选择“仍要打开”。保持系统全局保护启用；此操作只针对已核对的程序。

### 安装版

Windows MSI 和 Linux deb 只安装程序与文档，不注册后台服务、systemd unit 或任务计划。需要常驻运行时，安装后再执行 `feishu-bot daemon install`。安装包与便携包使用同一版本和同一 `SHA256SUMS.txt`。

Windows MSI 按当前用户安装到 `%LOCALAPPDATA%\feishu-bot`，不需要管理员权限；可双击或静默安装：

```powershell
Start-Process msiexec.exe -ArgumentList '/i', '.\feishu-bot-vX.Y.Z-windows-amd64.msi', '/qn' -Wait
& "$env:LOCALAPPDATA\feishu-bot\feishu-bot.exe" --version
```

当前 MSI 没有代码签名，Windows SmartScreen 可能提示。卸载通过“设置 > 应用”中的 `feishu-bot`，卸载不会删除自行创建的配置、状态库或日志。

Linux deb 把二进制安装到 `/usr/bin/feishu-bot`，文档安装到 `/usr/share/doc/feishu-bot/`：

```sh
sudo dpkg -i feishu-bot-vX.Y.Z-linux-amd64.deb
feishu-bot --version
sudo dpkg -r feishu-bot
```

`dpkg -r` 不会删除配置和数据目录。

### 从源码构建

需要 Go 1.25+。在仓库目录执行：

```sh
go build -trimpath -o ./bin/feishu-bot ./cmd/feishu-bot
```

Windows 输出 `./bin/feishu-bot.exe`。生产构建使用 `CGO_ENABLED=0`；运行二进制不需要 Go 编译器、Node.js、npm 或 CGO 动态库。源码更新后重新构建，再按[升级与回滚](#升级与回滚)替换运行中的二进制。开发检查见[开发与贡献](../CONTRIBUTING.md)。

上述构建未注入版本，`--version` 显示 `dev`，并附 Go 工具链记录的提交，例如 `dev-g1a2b3c4`（工作区有未提交改动时为 `dev-g1a2b3c4-dirty`）。用于常驻服务的本地构建建议注入 `git describe` 版本，便于 `--version`、`daemon status` 区分构建来源；需要 Git Bash 或其他 POSIX shell，且仓库已获取 tag：

```sh
version="$(git describe --tags --long --dirty --match 'v[0-9]*')"
CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/sean2077/feishu-bot/internal/cli.Version=${version#v}" -o ./bin/feishu-bot ./cmd/feishu-bot
```

结果形如 `0.5.0-3-g1a2b3c4`：最近的版本 tag、其后的提交数和提交短 SHA，未提交改动追加 `-dirty`。`--long` 使 tag 所在提交的本地构建显示为 `0.5.0-0-g…`，与发布产物的 `0.5.0` 区分；发布版本的注入见[版本发布](releasing.md)。版本字符串只用于显示和 `daemon.json` 记录，不参与兼容判断。

## 配置文件与凭据

```sh
./bin/feishu-bot init --config ~/.feishu-bot/config.json
```

`init` 创建配置父目录，以 0600 权限写入模板，拒绝覆盖已有文件。`config example` 打印同一模板，`config path` 打印解析后的配置路径，`config format` 把合法 JSON 原位改写为两空格缩进（只检查 JSON 语法，不校验字段）。

**配置路径**：`init`、`doctor`、`run` 和 `session run` 未传 `--config` 时只使用当前目录的 `config.json`；`daemon install` 与 `config path|format|explain` 依次查找 `--config`、当前目录 `config.json`、`~/.feishu-bot/config.json`（Windows 为 `%USERPROFILE%\.feishu-bot\config.json`）。缺少路径值、重复 `--config` 或拼错参数会直接报错，不会悄悄改用默认配置。

**部署目录**：`dataDir`（默认 `state`）、项目 `cwd`／`seedDir`／`trustedConfigDir` 和 `runtime.claudeExecutable`／`codexExecutable`／`agyExecutable` 的相对路径都以配置文件所在目录为基准；固定操作的 `actions[].cwd` 沿用旧版语义，相对路径以服务进程的工作目录为基准。`daemon install` 默认也把配置所在目录作为安装目录。因此应为配置选择一个固定目录，例如 `~/.feishu-bot`，不要放在源码 checkout 或带版本号的解压目录中。

**凭据**：飞书应用密钥从 `appSecretEnv`（默认 `FEISHU_APP_SECRET`）指定的环境变量读取，Claude 模型凭据从 `model.tokenEnv`（默认 `MODEL_AUTH_TOKEN`）读取；`model.extraHeaders` 的 `env:VARIABLE_NAME` 值和固定操作的 `env` 来源变量同样从环境读取。已有显式变量名继续有效，未配置时不会扫描其他账号或凭据；旧配置省略 `tokenEnv` 时，应补上实际变量名或设置新的默认变量。不要把密钥写进配置、命令参数或聊天，也不要提交 `service.env`。

**解析规则**：字段名区分大小写，未知字段直接拒绝；除旧版允许以 `null` 取默认值的少数可选容器外，`null` 也会被拒绝，可选字段请省略。配置语法错误不回显可能含密钥的原文。模板中的示例 ID、保留示例域名、模型占位名和占位凭据必须替换；群与私聊至少配置一项。`doctor` 报告这些未完成项，`run` 在连接飞书和打开运行状态前拒绝它们。

常用字段及默认值（取值范围由配置加载器校验，超出即拒绝启动）：

| 字段 | 默认 | 说明 |
|---|---|---|
| `tenantId`、`appId` | 无 | 飞书租户与应用 ID |
| `cardTitle` | `飞书助手` | 回复卡状态行左侧的机器人名；显示时为 `<bot 名> · <会话名>`，会话名取认领话题的本地会话名或当前会话的名称／自动标题，过长截断，没有可用名称时只显示 bot 名。`@` 提及始终使用 bot 名本身。空值使用默认，trim 后 1–40 字符且不能含控制字符，markdown 特殊字符渲染时转义。示例可用 `Example Bot` |
| `dataDir` | `state` | 状态库、工作区与隔离模式原生历史；须持久保存 |
| `model.baseUrl`、`model.model` | 无 | 见[模型、网络和时区](#模型网络和时区)；`smallModel` 省略时等于 `model` |
| `projects[]` | 至少一项 | 资源／权限单元；`maintainers` 必填，`permissionMode` 默认 `acceptEdits`，`nativeConfig` 默认 `isolated` |
| `projects[].permissionMode` | `acceptEdits` | `default`、`acceptEdits`、`bypassPermissions` 或 `auto`；`auto` 使用原生安全分类器，见[auto 权限模式](#auto-权限模式) |
| `projects[].bash.rejectCwdPrefix` | `false` | 拒绝以 `cd <当前原生 cwd> &&`／`;` 开头的 Bash 命令，减少重复审批噪音；不是安全边界，见[Bash cwd 前缀](#bash-cwd-前缀) |
| `projects[].env`、`projects[].envPassthrough` | 空 | 项目级原生进程环境变量；`env` 为非敏感字面值，`envPassthrough` 从服务环境复制凭据，见[项目环境变量](#项目环境变量) |
| `projects[].settingsFile` | 空 | 管理员维护的原生 settings 快照；只允许 `env`、`permissions.allow/ask/deny` 和 `autoMode`，见[项目设置文件](#项目设置文件) |
| `projects[].appendSystemPrompt`、`appendSystemPromptFile` | 空 | 二选一的项目系统提示词；只作为模型指引，不改变授权/权限，见[项目系统提示词](#项目系统提示词) |
| `projects[].preContext` | 空 | 新一轮人类输入前执行一个只读固定操作并注入带出处的背景材料；默认关闭，见[预检索上下文](#预检索上下文) |
| `projects[].owners` | 空 | maintainers 子集；仅用于 `forbidSelfApproval` 时的 owner 例外，不增加其他权限 |
| `projects[].approvals.forbidSelfApproval` | `false` | 开启后发起人不能批准自己的请求，owner 例外；见[审批资格与自批](#审批资格与自批) |
| `actions[].approvers` | 空 | 该操作的指定审批人；配置后替代 maintainers，不隐式加入 maintainers 或 owners |
| `actions[].approval` | `"card"` | `"card"` 逐次审批；`"none"` 仅在本轮 senders 全为项目 maintainers 时直接执行；`"open"` 对 active senders 直接执行，权限由动作自身判定；见[审批资格与自批](#审批资格与自批) |
| `actions[].timeoutMs` | `60000` | `readOnly` 上限 600000（10 分钟），非只读上限 1800000（30 分钟）；超过 10 分钟由 doctor 给 info；超时先中断等待 5 秒再强杀 |
| `projects[].feedback.enabled` | `false` | 在最终 Done 回复卡上显示「有用／无用」反馈，见[回复反馈](#回复反馈) |
| `feedback.export.enabled`、`feedback.export.dir` | `false`、空 | 维护前按项目、UTC 日期归档反馈；开启时 `dir` 必填且目录须已存在，见[回复反馈](#回复反馈) |
| `projects[].displayWorkspace` | 空 | 回复卡工作目录显示：`full`、`basename`、`project`、`hidden`；空时群聊显示项目 id，私聊显示完整路径 |
| `projects[].autoCompactWindow` | 0（原生默认） | 为该项目的原生进程设置 `CLAUDE_CODE_AUTO_COMPACT_WINDOW`（100000–1000000 token）；原生自动压缩在窗口减去 summary buffer 后触发，略低于该值。网关只注入变量，不自行压缩；0 或缺省保持原生默认 |
| `groups[]`、`dms[]` | 空 | 群与私聊授权，见[飞书应用与授权](#飞书应用与授权) |
| `groups[].topicHistory` | `"topic"` | `"topic"` 默认只读当前话题；`"chat"` 允许 `read_chat_history` 的 `scope: "chat"` 读取同群时间线和其他话题。只适用于 `sessionScope: "thread"`，其他群配置会在加载时拒绝 |
| `dms[].historyChats` | 空 | 私聊跨群读取白名单：`[{"chatId","name"}]`，目标必须是显式 `groups[]` 绑定；发起人须为目标群 maintainer 或显式 member（`allowAllMembers` 不算），只读文本并审计；读取后本轮写操作改为 DM 用户审批（`approval: "none"`／`"open"` 的固定操作除外，仍直接执行并记 `tainted=true`） |
| `dms[].adoptRoots` | 空 | 本地 Claude Code 会话认领根目录。仅当该私聊绑定的项目 `nativeConfig: "inherit"` 时允许；每个目录须存在，按配置文件目录解析并转为物理路径，且不得与 `dataDir/rooms` 相互包含。未设置时认领完全关闭 |
| `groups[].idleNewSessionMs`、`dms[].idleNewSessionMs` | 0（关闭） | 聊天范围会话闲置超过该毫秒数后，下一条人类输入自动新建会话；只对 `sessionScope: "chat"` 的群和私聊生效，thread 群话题和认领话题不受影响；上限 30 天 |
| `adoptedArchiveMs` | 604800000（7 天） | holder 已不存活且超过该时长没有活动的认领话题在定期清理中标记 `archived` 并删除 endpoint 文件；0 关闭自动归档，上限 365 天 |
| `runtime.maxWorkers`、`runtime.idleMs` | 8、900000 | 活跃原生进程上限（1–128）与空闲回收时间，见[容量与恢复](#容量与恢复) |
| `limits.backgroundMessages`／`backgroundMs` | 0／900000 | 非 @ 群消息缓存条数（0–200）与保留时间；默认不缓存 |
| `limits.textChars` | 20000 | 单条输入正文字符上限（100–200000），超出时明确拒绝 |
| `limits.inboxPerRoom` | 64 | 每个聊天的待交付输入上限（1–64）；话题范围群按全群计算 |
| `limits.messagesPerMinute` | 30 | 每个聊天中每位作者的每分钟消息上限（1–1000） |
| `limits.attachmentBytes` | 20 MiB | 单个附件上限，最多 100 MiB |
| `limits.approvalMs` | 300000 | 审批与追问等待时间（1 秒–1 小时） |
| `limits.updateMs` | 1000 | 回复卡流式更新间隔（250–30000 ms） |
| `limits.imageBatchMs` 等 | 0 | 连续图片合批，见[连续图片](image-batches.md) |

`modelProfiles`、`runtime.claudeExecutable` 与容量参数分别在下文说明。场景化配置片段见[使用场景](usage.md)。

回复卡页脚的工作目录由 `projects[].displayWorkspace` 控制：`full` 显示绝对路径，`basename` 只显示目录名，`project` 显示项目 id，`hidden` 不显示。省略时群聊默认 `project`、私聊默认 `full`；已有卡片保留生成时的内容。该设置只影响展示，不改变原生工作目录。

### 项目后端

`projects[].defaultHarness` 指定房间首次创建会话和执行无参数 `/new` 时使用的后端，缺省为 `claude`。`allowedHarnesses` 省略时只启用默认后端。下面的项目片段使用服务账户已有的 Codex 和 agy 登录配置。

```json
{
  "id": "development",
  "maintainers": ["ou_example_owner"],
  "nativeConfig": "inherit",
  "defaultHarness": "codex",
  "allowedHarnesses": ["codex", "agy"]
}
```

将群聊或私聊的 `projectId` 指向这个项目。在项目使用的服务账户下先完成 CLI 登录，再运行 `feishu-bot doctor --config <path>`。需要指定安装位置时设置 `runtime.codexExecutable` 或 `runtime.agyExecutable`。所有项目都只启用 Codex 或 agy 时可以省去顶层 `model` 和 Claude 凭据。需要三个后端时把 `claude` 加入允许列表，并填写原有 Claude 模型配置。

- `nativeConfig: "inherit"` 使用运行服务的系统账户及对应原生配置目录（`CLAUDE_CONFIG_DIR`、`CODEX_HOME`、`ANTIGRAVITY_APP_DATA_DIR` 均按同一规则核对）。Windows 服务、systemd 或自定义目录可能与交互终端不同；认领本机话题需要相同的原生配置身份。
- 默认 `isolated` 在房间的托管目录中保存 CLI 配置。可以预先在该配置环境完成登录，或用项目的 `envPassthrough` 显式提供对应后端的模型凭据。飞书应用密钥、Claude 模型凭据和其他项目操作的秘密不会随托管后端启动传入。
- 在飞书执行 `/new codex` 或 `/new agy`。会话创建时固定后端；`/sessions` 可查看后端，`/resume` 在同一房间恢复原会话。托管进程就绪后，`/model` 列出当前账户的原生可选模型，`/model <模型ID>` 在会话空闲时保存选择并从下一轮起使用。
- 托管 Codex 和 agy 均支持多轮对话、流式正文与思考展示、图片／文件附件、原生审批、`/compact`、`/usage`、停止与飞书 MCP 工具（历史读取、附件下载、发送文件、固定操作 `actions` 与 `mention_bot`），并映射项目 `permissionMode`（`default`、`acceptEdits`、`auto` 及显式配置的 `bypassPermissions`）。Codex 额外支持运行中补充／插队（`turn/steer`）、多题追问卡片与原生标题同步；agy 忙时普通消息按顺序进入下一轮，启动时默认传入 `--disable-telemetry`。混合启用 Claude 与 Codex／agy 的项目可保留 `allowedTools`、`settingsFile`、`trustedConfigDir` 与 `bash.rejectCwdPrefix`（仅作用于 Claude 会话）；纯 Codex／agy 项目拒绝这些仅 Claude 生效的字段。
- 群绑定通过 `members` 和项目 `maintainers` 列出可使用原生 CLI 的人。启用 Codex／agy 的项目要求成员明确列名，不能使用 `allowAllMembers: true`。Windows 上若 PATH 同时存在 `codex.cmd` 和 `codex.exe`，网关优先选择原生 `.exe`；若只有 `.cmd` 包装脚本，请把 `runtime.codexExecutable` 指向原生可执行文件。共用服务账户的成员应彼此信任。文件工具遵循原生 CLI 和操作系统的访问权限，房间 HOME 只分开配置和登录资料。对需要互相保密的工作区使用独立系统账户、状态目录和网关实例。
- `doctor` 对 Codex 运行 `app-server --help`，对 agy 运行 `acp --help`。使用继承配置时还核对相应资料目录是否存在。实际验收应再从飞书发起任务，完成一次需要批准的操作，停止或重启服务后追问上一轮的内容。

## 飞书应用与授权

创建飞书自建应用，开启机器人、消息接收和长连接，并配置交互卡片回调。基本交互需要接收群 @／私聊消息、发送回复与操作消息表情的权限。表情写入结果未知时的核对及完成表情回滚会读取本应用的消息表情列表，需要具有 `im:message.reactions:read` 或可用的 `im:message:readonly` 权限；没有读取权限时不应强行重发未知表情。按需历史工具还需要消息历史读取权限；群历史需相应的群消息读取范围，通常包括 `im:message.group_msg`。权限须在控制台申请并发布，最终以应用的实际可用范围为准。

原生打字效果需要应用可调用 CardKit 卡片创建及内容更新接口，通常须开通并发布 `cardkit:card:write`。明确的权限拒绝发生在发送消息之前时，可降级为同卡整卡更新；超时或结果未知不会触发重复发送。CardKit 的消息与卡片 ID、递增序列和最后确认快照保存在 `dataDir` 的状态库内，重启后的更新继续使用原卡片。实际手机和桌面效果仍需分别验收。

开发、测试和常驻部署使用独立应用及数据目录。同一应用的多个长连接可能分流事件，不能按广播订阅使用。

即使拥有读取群消息的权限，网关也只处理已授权的事件。授权与触发规则（显式群绑定、`chatId: "*"` 兜底绑定、`members`、`allowAllMembers`、维护者、明确 @、私聊 `dms`）以[对话行为](conversation-contract.md#授权与触发)为准；以下只列配置要点。

```json
{
  "groups": [
    { "chatId": "oc_example_group", "projectId": "assistant", "members": ["ou_example_member"] },
    { "chatId": "oc_example_team_group", "projectId": "assistant", "allowAllMembers": true, "sessionScope": "thread", "topicHistory": "chat" },
    { "chatId": "oc_example_open_group", "projectId": "assistant", "allowAllMembers": true },
    { "chatId": "*", "projectId": "assistant" }
  ]
}
```

以上是合并到完整配置的群片段。

- 省略 `members` 或设为 `[]` 只允许项目维护者。`chatId: "*"` 至多出现一次，只覆盖未显式绑定的群，默认也只允许维护者；在兜底条目上添加 `members` 会为所有这些群追加获准作者，设置 `allowAllMembers: true` 则放开这些群的所有用户。`allowAllMembers` 不改变管理命令和审批所需的维护者身份，也不作用于私聊。
- `mentionOptional: true` 让该群所有获准作者的普通消息和命令无需 @；默认 `false`，只免除 @，不改变群与作者授权，修改后需重启。应用还需能收到未 @ 机器人的群消息（通常为 `im:message.group_msg`，以控制台实际发布范围为准），否则事件不会到达网关。仅建议用于成员很少且互信的小群。
- `allowOtherBots: true` 只允许在显式群上开启，默认 `false`；开启后其他机器人的消息可入站和进入历史，但只有明确 @ 本机器人才触发，同一话题同一机器人最多连续 2 轮。可选的 `otherBots` 名单供 `mention_bot` 使用：`[{"appId":"cli_example","name":"Helper","openId":"ou_example_bot"}]`；`openId` 是飞书的 open_bot_id，post 的 at 元素不接受 appId，缺少 `openId` 时只可读取该机器人消息、不能 @。名单项只接受显式群绑定；`mention_bot` 仅项目 maintainer 可调用，且本轮所有 senders 都必须是 maintainer。
- `sessionScope: "thread"` 让该群每个飞书话题使用独立会话；默认 `"chat"` 保持全群一条当前会话。可写在 `chatId: "*"` 兜底条目上，显式绑定优先；修改后需重启，原范围的会话保留，切换前请先处理完待交付输入。该模式不需要额外的消息权限；飞书拒绝话题回复的群（错误码 230071）应保持 `"chat"`。同一群的话题共用工作区、原生 HOME 和自动记忆，每个活跃话题占一个 `runtime.maxWorkers` 名额，话题较多的群应相应调大或设置 `runtime.maxWorkersPerChat`；`messagesPerMinute` 与 `inboxPerRoom` 仍按全群计算。行为细节见[话题会话](conversation-contract.md#话题会话)。
- `idleNewSessionMs` 按 `groups[]`／`dms[]` 条目配置，默认关闭。聊天范围的会话超过该时长没有已接收的人类输入时，下一条普通消息会先停止旧的空闲原生进程、建立新会话并在回复卡上提示；效果等同自动 `/new`，旧会话保留，可用 `/resume` 回到。管理命令、`/btw`／`/ps`、机器人消息和有待交付输入的聊天不触发；`/resume` 会刷新活动时间，因此切回旧会话后的下一条输入不会被立刻新建。thread 范围群的话题和认领话题不使用该设置。

`groups[].topicHistory` 默认 `"topic"`，保持话题会话只读当前话题。设为 `"chat"` 后，`read_chat_history` 接受 `scope: "chat"`：不带 `threadId` 读取本群时间线，带 `threadId` 只能读取已在本聊天观察到、且属于本群的话题；`expandThreads: true` 会并发读取最近 20 个话题、每话题最多 10 条回复，并按最近回复时间倒序。发现话题时会把群时间线窗口放宽到 3 天再按回复时间筛选，因此更早创建但近期有回复的话题可能仍不在本页；返回统计 `threads`、`expanded`、`omittedThreads`、`omittedReplies`、`failedThreads`，总正文预算沿用 40000 字，先减少每话题回复数，再减少话题数；单个话题读取失败时跳过并降级，全部发现话题都失败才报错。`history_chat_scope_read` 的 `threads` 列出所有被发现的话题根，不只是最终展开的那些。其他话题的消息带 `background: true`，仍按当前群的作者规则过滤；绝不跨群。该字段只对 `sessionScope: "thread"` 有意义，配置在普通群上会加载失败，避免被静默忽略。

`dms[].historyChats` 默认空，只在私聊绑定上生效：

```json
{
  "dms": [{
    "userId": "ou_example_owner",
    "projectId": "assistant",
    "historyChats": [
      { "chatId": "oc_example_team_group", "name": "team group" }
    ]
  }]
}
```

目标 `chatId` 必须是 `groups[]` 中显式绑定的群，不能是 `*` 兜底或私聊；同一私聊内 `name` 与 `chatId` 合并后必须唯一。配置后，该私聊的 `read_chat_history` 可传 `chat`（配置名或 chatId），其余参数与 `scope: "chat"` 相同；目标群是话题模式时复用群时间线和 `expandThreads`。每次调用（包括游标续页）都要求存在活动人类请求，发起人必须是该 DM 用户，并且在目标群 `maintainers` 或显式 `members` 中；`allowAllMembers` 不构成跨群授权。跨群结果只含文本，不返回附件，`fetch_attachment` 对目标群消息不可用；`threadId` 仍需先通过时间线或展开观察到。读取成功后本轮标记为污染：写工具、`send_file`、非只读 `project_action` 和未知工具需要 DM 用户确认，只读工具放行；非只读 action 先由 DM 用户确认污染，再按原有 approvers／`forbidSelfApproval` 审批，污染确认不能替换原审批。`actions[].approval: "none"` 或 `"open"` 的非只读 action 例外：维持直接执行，不弹污染确认，`action_started` 审计记 `tainted=true`。新的用户输入且后台任务结束后清除标记，`/stop`、超时和 worker 结束一律拒绝挂起的污染审批。每次跨群读取写 `history_cross_chat_read`，每次污染审批写 `tainted_turn_prompt`，都不记录正文。详细边界和残余风险见 [SECURITY](../SECURITY.md)。

污染下非只读 `project_action` 需要污染确认和原审批两张卡，最长约 `2 × approvalMs`。如果管理员把 `MCP_TOOL_TIMEOUT` 或该 MCP server 的 `timeout` 设得比这更短，模型会收到工具超时报错（`mcp_call_unanswered`）；但审批完成后操作仍可能在后台执行，调用方必须按结果未知处理，不能重放。

- `limits.backgroundMessages` 默认 **0**：不缓存、不预注入非 @ 群消息。需要前文时由 Agent 调用当前聊天限定的历史工具，参见[飞书历史接口](https://open.feishu.cn/document/server-docs/im-v1/message/list)。

本地排查授权可用 `config explain --chat oc_example_group --user ou_example_member --mentioned --json`：它复用真实房间、作者和触发规则，解释显式／兜底／私聊绑定、是否允许触发、会话管理与工具审批权限。私聊加 `--chat-type p2p`，模拟机器人消息加 `--bot`。该命令不联网、不打开状态库、不创建工作区、不读取密钥；结论只说明配置策略，不代表真实成员或飞书权限已经验证。

## 模型、网络和时区

`model.baseUrl` 使用 Claude Code 可调用的 Anthropic Messages 兼容地址（对应 `ANTHROPIC_BASE_URL`），`model`／`smallModel` 填实际模型 ID。可直连服务商或兼容网关；不做协议转换，不保证任意兼容模型都具备同样的工具与多模态能力。地址支持路径前缀，末尾 `/v1` 去重，不能包含凭据、查询串或片段。默认要求 HTTPS；`allowHttp` 仅用于明确选择的本地测试。`extraHeaders` 可引用 `env:VARIABLE_NAME`，缺失引用和头注入在运行前拒绝。模型额度与限流由上游控制，`runtime.maxWorkers` 只限制活跃原生进程数。

对 Claude 后端，可选 `model.effort` 指定原生默认 effort；`modelProfiles` 是管理员定义的命名模型配置，只允许 `model`、`smallModel`、`effort`，不能覆盖端点、凭据或工具权限。`projects[].modelProfile` 可指定该项目未显式选择配置时的默认项，值须引用已声明的配置或 `default`，否则配置加载失败；会话显式选择 `default` 会固定使用部署默认，不跟随项目默认。认领话题在未显式选择时沿用终端会话的原生 Claude Code 配置（同一模型、参数和凭据），网关不注入自己的模型环境；显式选择后按会话选择、项目默认、部署默认解析。项目默认改变后，未选中配置的会话在下次原生进程启动或续接时切换模型并保留历史。聊天内 `/model` 查看并选择，`/profile` 同义；选择按会话保存，等待安全轮次边界后生效并保持原生 ID。未配置时使用默认模型。effort 支持由原生 CLI／模型服务决定，不用额外提示词模拟推理控制。[配置与行为](usage.md#会话模型配置)

Go 飞书 HTTP／WebSocket 客户端使用系统证书及 Go 的代理环境规则（`HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY`）；原生 Claude 还接收获准的代理和证书环境。为 Go 服务安装的系统 CA 与 Claude 的 `NODE_EXTRA_CA_CERTS` 等配置需要分别验证，不能以一方连接成功推断另一方成功。不要关闭证书校验。

时区跟随环境，不绑定地区。需要一致的时间解释时可设置 `TZ=UTC`，它同时影响原生进程与输入元数据；未设置时使用主机时区。无法取得 IANA 时区名的主机（如 Windows）按当前偏移提供 `UTC±hh:mm` 形式；需要具体地区名（含夏令时规则）时请设置 `TZ`，发布二进制内置时区数据库，Windows 上同样可用。模型回复跟随请求语言，内置提示主要为中文。

## 直接使用本地目录与原生配置

已有本地工作流可以显式设置项目 `cwd`，直接在该目录运行，不复制到聊天工作区。相对路径以配置文件目录为基准；目录必须已存在。`cwd` 不能与 `seedDir` 或 `trustedConfigDir` 同时设置，避免混淆直接使用和复制配置。附件仍由各聊天分别保存；不同聊天指向同一目录时会共享文件，不提供文件写入隔离。

话题范围默认仍共用该群的项目目录。需要并行修改代码时，管理员可以先准备互不重叠的目录或 Git worktree，再用显式群绑定的 `threadWorkspaces` 将话题根消息 ID 绑定到目录：

```json
{
  "groups": [{
    "chatId": "oc_example_development",
    "projectId": "local-assistant",
    "sessionScope": "thread",
    "threadWorkspaces": {
      "om_example_feature_a": "./worktrees/feature-a",
      "om_example_feature_b": "./worktrees/feature-b"
    }
  }]
}
```

该片段合并到已有完整配置，保留原有成员策略。在目标话题内发送 `/status` 可查看话题根消息 ID 和当前配置的工作区绑定，`/status --json` 对应 `threadRoot`／`workspaceBinding`（空绑定表示使用群默认目录）。键是根消息的 `message_id`（话题内事件的 `root_id`），不是 `thread_id`。绑定仅适用于 `sessionScope: "thread"` 的显式群，不能配置在 `chatId: "*"` 上。相对路径以配置文件目录为基准，目标必须已存在且不能与网关房间状态目录重叠；`doctor` 检查目录是否存在。聊天消息不能新增或修改绑定。

绑定的话题直接使用目标目录，优先于项目 `cwd`，不执行该项目的 `seedDir`／`trustedConfigDir` 复制，不初始化或改写已有 `.git`；未绑定的话题继续原有项目目录规则。修改配置后须正常停止并重启服务。已有会话若曾在另一目录启动，或旧会话缺少可核对的启动身份，会拒绝续接并提示恢复原配置或在该话题显式 `/new`；原生会话 ID、历史和旧目录保留，不自动搬迁。新增会话沿用该话题当前绑定。

工作目录或原生配置与历史会话的启动记录冲突时，网关保留排队输入，暂停这个房间的自动启动，并在话题内提示恢复步骤。可通过 `/status` 或 `/inputs` 查看原因。恢复原启动配置并重启服务后，网关会重新核对身份，符合条件时继续处理排队输入。若决定使用新目录，先用 `/new` 建立新会话，再重发要处理的问题。

绑定改变原生工作目录及该目录加载的项目规则，不改变房间键、权限模式、原生 HOME 或话题附件范围；同一群的原生配置和会话记录仍可能共享，原生记忆按 Claude 的项目路径规则使用。需要不同文件互不覆盖时，必须绑定互不重叠的目录；把多个话题绑定到同一目录仍然共享文件。网关不自动创建、调度或清理 worktree，目录绑定也不构成同账号安全沙箱。

共享目录也会影响原生持久定时任务。Claude Code 2.1.317 的 `CronCreate` 在 `durable: true` 时将任务保存在原生项目根目录的 `.claude/scheduled_tasks.json`，其协调锁同样按项目划分；创建进程退出后，同项目的另一原生会话可以接收该任务。网关独立的聊天映射不能保证这些任务仍由原聊天执行或交付，`CronList` 也可能看到同项目的持久任务。因此不能把共享 `cwd` 下的持久任务当作已隔离到聊天的能力；需要这种归属保证时，应使用互不重叠的原生项目目录，并单独验收恢复和交付。会话内的非持久任务仍使用原生调度，不因保存了 session ID 就承诺进程退出后继续运行。网关不会复制、接管或自动重放原生定时任务。

`nativeConfig` 默认 `isolated`，各聊天使用独立原生配置。设为 `inherit` 时，使用服务账户的原生 Claude 配置，保留 `CLAUDE_CONFIG_DIR` 原本的设置或未设置状态：未设置时，用户 settings 在默认 `.claude` 目录，全局 MCP 等配置仍使用用户主目录的 `.claude.json`，不改为 `.claude/.claude.json`。用户配置、hooks、技能、MCP 和插件按原生 Claude 的加载规则生效；这也会加载对应工作目录中的项目规则。`inherit` 可配合 `cwd`，也可在独立聊天工作目录中使用。先审核这些配置及其执行权限，再开放给获准聊天。

```json
{
  "projects": [{
    "id": "local-assistant",
    "maintainers": ["ou_example_maintainer"],
    "cwd": "./local-work",
    "nativeConfig": "inherit",
    "permissionMode": "bypassPermissions"
  }]
}
```

以上是合并到完整配置的项目片段。`permissionMode` 可选 `default`、`acceptEdits`（默认）、`bypassPermissions` 和 `auto`。`bypassPermissions` 是显式选择的原生 YOLO 权限模式：它跳过常规工具权限确认，但不取消显式 deny／ask 规则或原生规则；追问仍需交互，网关的受控操作、发送文件等独立确认也不因此全部放行。不要把该选项理解为聊天成员获得管理员权限。权限边界见[权限与信任范围](../SECURITY.md)。

### auto 权限模式

`permissionMode: "auto"` 使用 Claude Code 的原生安全分类器判断白名单外的操作，不再为这些操作弹维护者审批卡。它不是安全沙箱：`permissions.deny` 仍是硬边界（被 deny 的工具不会出现在原生工具列表中）；`permissions.ask` 仍会把请求交给网关的维护者审批流程；PowerShell、Bash 等其他执行工具如需限制，也要分别配置 deny/ask。分类器只做一次性判断，不替代最小权限、外部系统额度和审计。

网关只为 `auto` 项目注入 `CLAUDE_CODE_AUTO_MODE_SERVER=0`，强制 CLI 使用本地分类器；其他项目、API_KEY 和 `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` 保持不变（项目 env/settings 不能覆盖该变量，`claude_code_` 前缀已保留）。分类器读取与主模型相同的 `model.tokenEnv` 凭据，请求发往同一个 `model.baseUrl`，模型名固定为 `claude-sonnet-5`（不是 `model.model`）。部署侧必须让该端点支持这个模型名并接受现有凭据，否则分类器请求失败，CLI 会 fail-closed：相关工具不执行并提示自动模式不可用。

每次分类先发一段 `max_tokens=64` 的快速判断，只有需要深度判断时才再发一段 `max_tokens=8192` 的请求；只快筛即放行时只发一段。每次分类最多两段请求，会计费。真实网关上的单次分类约 40 秒，这是外部真实 CLI 测量值；本地假 Messages 服务无法复现该延迟。分类器请求包含当前会话 transcript、CLAUDE.md 和相关工具输入，因此 auto 只应用于可信的项目和模型端点。

本地 2.1.321 + 假 Messages + 本地 HTTPS 代理实测（AUTH_TOKEN only、`DISABLE_TELEMETRY=1`、`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`、`CLAUDE_CODE_AUTO_MODE_SERVER=0`）：分类器请求走配置的 `baseUrl`，`Authorization` 头可用，模型为 `claude-sonnet-5`；代理未观察到 `baseUrl` 之外的出站连接。该测量只覆盖一轮本地 fixture，不是完整抓包，其他可能目的地以 Claude Code 官方说明为准。`settingsFile.autoMode` 会原样透传；2.1.321 本地 fixture 验证 CLI 正常启动且分类器运行，但未在分类器请求中观察到测试标记，CLI 是否使用其中内容未验证。

分类器拦截时直接返回工具错误，不经过 `can_use_tool`；网关写 `auto_mode_denied` 审计，并在当前回复卡追加一条「安全分类器拦截了 <工具名>，操作未执行；如需执行请联系维护者。」。分类器不可用或无法评估时写 `auto_mode_unavailable`（`kind=unavailable|unevaluable`），卡片提示「自动模式安全审查不可用，<工具名> 未执行；请联系维护者。」。每轮最多一条卡片提示；工具输入不进入卡片或审计。`doctor`、`config explain` 和 `/status` 会显示配置/生效的权限模式；auto 分类器是否真的可用只能在运行时由工具结果确认，doctor 标为 `not_checked`。

`nativeConfig: "inherit"` 时，原生文件钩子会拒绝范围覆盖网关状态目录（`dataDir` 下的房间目录）的 Grep／Glob，例如对用户主目录整体搜索；请搜索项目目录或更具体的子目录。Grep／Glob 的路径还须是普通绝对路径或相对路径：首尾不可见字符、`~` 展开、Windows 无盘符的根路径、驱动器相对路径、UNC 与设备路径（`\\?\`、`\\server\share`）均被拒绝，共享目录请映射盘符后使用；Windows 上路径经过目录联接（junction）或其他重解析点时也会被拒绝。这只是纵深防护，同账号目录不是安全沙箱，Bash 仍可读取同账号可访问的文件。

### Bash cwd 前缀

`projects[].bash.rejectCwdPrefix` 默认 `false`。开启后，原生 PreToolUse `tool` hook 对 Bash 命令做一次轻量检查：去掉首尾空白后，命令以 `cd <目标> &&` 或 `cd <目标>;` 开头，且目标规范化后等于该 worker 的原生 cwd（`workspace.Work` 的物理路径）时，直接返回可执行的 deny 说明，提示模型去掉开头的 `cd` 后重试。它只检查开头的那一个 `cd`，不再解析后续命令。

规范化规则：去掉单引号或双引号；`/` 与 `\` 等价；去掉末尾分隔符；Windows 比较不区分大小写，Linux／macOS 区分；Windows 上 MSYS 形式 `/c/Users/...` 先转换为 `C:\Users\...`；`~` 只在未加引号时按传给原生进程的 `HOME` 展开（isolated 下是工作区 home，不是真实用户 home）。不展开环境变量，也不处理 `cd -`、`cd ..`、`pushd`；`cd` 到其他目录、子目录或不带 `&&`／`;` 的命令不拦。

这是审批噪音优化，不是安全边界：模型可以去掉开头的 `cd` 后重新执行，届时仍按原生 allow/ask/deny 规则判断。每次触发写 `bash_cwd_prefix_rejected` 审计（room 为当前房间，detail 只有 `session`），不记录命令全文。开启不需要改动线上配置；由维护者在项目上显式打开。

`runtime.claudeExecutable` 指定原生 Claude Code 可执行文件，相对路径以配置文件目录为基准；省略时使用服务账户 PATH 中的 `claude`。Go 版不内置或自动下载 CLI。`doctor` 执行选定程序的 `--version`，确认其能启动并标识为 Claude Code；继承模式还检查原生配置目录存在，但不执行 hooks、MCP 或插件，不证明它们已可用。升级 CLI 后按[验证与验收](validation.md)重跑协议回归。

隔离模式的原生历史随 `dataDir` 保存；继承模式的原生历史位于共享 Claude 配置目录的 `projects` 树中，按原生 cwd 归档。因此继承部署须同时备份网关状态与实际 Claude 历史目录。共享历史位置不代表其他聊天可以通过 `/sessions` 或 `/resume` 访问这些会话，也不会自动导入其他桥接服务的历史映射。

会话首次创建后固定其工作目录与原生配置身份。修改 `cwd` 或 `nativeConfig` 后，应明确新建会话；已有会话不能通过重启或回收悄悄转到另一个目录或配置身份，恢复失败保留原映射并报错。

## 项目环境变量

`projects[].env` 与 `projects[].envPassthrough` 把变量注入该项目的原生 Claude 进程及其 Bash／工具子进程，用于区分同一部署中的多个项目，或为隔离模式补充工具配置和凭据。两者按项目生效，不改变其他项目、工作区、原生 HOME 或会话身份。

- `env` 是变量名到非敏感字面值的映射；值必须非空且不含 NUL。URL、profile 名、目录等非敏感值放这里；不要把密钥写在这里：变量名疑似凭据（`TOKEN`、`SECRET`、`PASSWORD`、`PASSWD`、`API_KEY`、`AUTHORIZATION`、`CREDENTIAL`、`PRIVATE_KEY` 等按段匹配）时，`doctor` 报告失败并提示改用 `envPassthrough`。
- `envPassthrough` 是变量名列表，只放密钥；运行时从网关服务进程环境（包括 `service.env`）按名复制。缺失或空值时该变量不注入，`run` 仍会启动；但声明的名字视为部署要求：`doctor` 失败，`daemon install` 和升级会在改动现有安装前拒绝。下游工具应把缺失报告为未配置，而不是假设变量一定存在。
- 加载配置时按大小写不敏感拒绝重复名、`env` 与 `envPassthrough` 的交叠，以及保留名。启用 Codex 或 agy 的项目还保留 `CODEX_HOME`（启用 agy 时另保留 `ANTIGRAVITY_APP_DATA_DIR`），其值由部署环境和 `nativeConfig` 确定。保留名包括 `HOME`、`USERPROFILE`、`HOMEDRIVE`、`HOMEPATH`、`CLAUDE_CONFIG_DIR`、`CLAUDECODE`、`NODE_OPTIONS`、`DEBUG`，前缀 `ANTHROPIC_`、`CLAUDE_CODE_`、`CLAUDE_AGENT_SDK`、`FEISHU_ACTION_`、`FEISHU_REQUEST_`，以及 `appSecretEnv`、`model.tokenEnv`、`model.extraHeaders` 中 `env:NAME` 引用的变量和各项目 `actions[].env` 引用的源变量。固定操作的凭据只应进入操作子进程，不能通过项目 passthrough 交给原生 Agent；违规时加载失败，错误只包含项目 ID、变量名和原因，不包含值。
- 项目变量在隔离／继承边界和代理、CA 变量之后叠加，因此可以覆盖同名继承值或代理设置；Windows 上写入前会删除仅大小写不同的同名键。
- 环境只在下一次原生进程启动时生效，不进入房间键、会话身份或 resume 判断。修改配置后，等待空闲回收或显式 `/new`，新进程才使用新值。
- 项目环境不进入固定操作子进程；固定操作仍只使用 `actions[].env`。
- 这些变量对该项目所有获准聊天的原生工具和 Bash 可见，不是权限或信任隔离边界；权限仍由 `permissionMode`、`allowedTools` 和原生规则决定。见[权限与信任范围](../SECURITY.md)。

原生 settings 的 `env` 块会覆盖进程环境中的同名变量；隔离模式会加载工作目录的 project settings，继承模式还会加载 user／local settings。因此不要在原生 settings 的 `env` 中定义同名变量来“覆盖项目值”：项目值只在 settings 未定义该变量时生效。该优先级已用 Claude Code 2.1.319 的显式 `--settings` 和用户 settings 验证；固定回归版本 2.1.321 未单独复验。

替换 `HOME`／`USERPROFILE` 后，部分工具不再读取默认配置目录。优先用工具自身的配置目录变量指向真实目录，例如 `GLAB_CONFIG_DIR`、`LARKSUITE_CLI_CONFIG_DIR`，不要为了工具配置放宽原生 HOME 边界。不同工具、版本和登录态存储方式的兼容性不同，需按实际版本验证；SSH 客户端是否读取替换后的 HOME 也随平台和调用方式而异，需要时使用显式 `-F`。

`doctor` 对每个 passthrough 变量做存在性检查（只报存在，不显示值，占位值算失败）；`doctor` 可以配合 `--env-file` 检查部署环境。`config explain` 在项目视图中列出 `env` 名和 passthrough 名，只给名字不给值；它不加载 `--env-file`，因此不判断变量是否存在。`daemon install` 在没有 `--env-file` 且没有已有 `service.env` 时，会把当前环境中已存在的 passthrough 值写入生成的 `service.env`；已有 `service.env` 不会被当前环境的新值覆盖，新增 passthrough 后须用 `--env-file` 提供完整变量。

passthrough 值中长度不少于 8 个字符的值会加入日志、回复卡和通知中的脱敏；更短的值不加入。这个阈值不区分内容，因此较长的普通 URL 等非密钥值也可能在回复卡或日志中被替换，而短凭据不会被脱敏。非敏感值应放在 `env`，只把密钥放进 `envPassthrough`；脱敏是尽力而为，不能替代外部凭据的权限和轮换管理。

```json
{
  "projects": [{
    "id": "team-tools",
    "maintainers": ["ou_example_maintainer"],
    "nativeConfig": "isolated",
    "env": {
      "PROFILE": "team",
      "GLAB_CONFIG_DIR": "/srv/example/tool-config/glab"
    },
    "envPassthrough": ["TEAM_GITLAB_TOKEN"],
    "actions": []
  }]
}
```

以上是合并到完整配置的项目片段。同一部署中的其他项目可以各自设置不同的 `env` 值；共用的 `cwd`、原生 HOME 和权限规则不受影响。

## 项目设置文件

`projects[].settingsFile` 指向一份由管理员维护的原生 Claude settings 文件。网关在每次启动原生进程时读取并校验它，把其中的 `env`、`permissions.allow/ask/deny` 与模型环境（仅 inherit）合并成一份 0600 私有临时文件，通过 `--settings` 传入；进程结束后删除。相对路径以配置文件目录为基准，可以和 `cwd` 一起使用。settingsFile 不进入会话身份或 resume 判断。

只允许顶层 `env`、`permissions` 和 `autoMode`。`permissions` 只允许 `allow`、`ask`、`deny`；每个值必须是非空字符串数组，元素非空且不含 NUL。`env` 的变量名、值、保留名和与 `projects[].env`／`envPassthrough` 的交叠按[项目环境变量](#项目环境变量)的规则校验。`autoMode` 必须是 JSON 对象，网关不逐项校验其内容，已知字段（如 `environment`、`allow`、`soft_deny`）和未知子字段都原样透传给原生 CLI；它是管理员信任的分类器提示输入，不是普通聊天的可配置项。`permissionMode` 不是 `auto` 时也允许透传，CLI 会忽略。`defaultMode`、`hooks`、`additionalDirectories`、`apiKeyHelper`、`model` 等其他顶层键一律拒绝，不会静默忽略或透传，因为其中一些会执行代码或覆盖网关管理的模式。文件必须是 UTF-8 JSON 对象，最大 1 MiB。错误只报告项目、文件路径、字段或变量名，不报告值、规则内容或 `autoMode` 子字段值；服务日志和 `doctor` 会显示具体失败字段。上游 settings 生成器新增顶层字段前，应先确认 feishu-bot 已支持，否则该项目的原生进程会拒绝启动。

文件按快照读取：修改后，下一次原生进程启动（空闲回收或 `/new`）才生效；网关不监视文件变化。文件缺失、不可读、超限、JSON 损坏或字段不合规时，该原生进程拒绝启动；输入保留、不重放，聊天收到泛化的启动失败提示，服务诊断只记录脱敏后的路径／字段，已有会话映射不变。同一条待交付输入因启动失败只提示一次；新输入会再提示一次。`doctor` 对每个配置了 `settingsFile` 的项目做同样的存在、可读和结构检查，不显示规则内容；`run` 启动本身不读取该文件，但 `daemon install`／升级预检使用完整 doctor 报告，会因此拒绝。

合并规则：

- 未配置 `settingsFile` 时行为不变：isolated 不传 `--settings`，inherit 仅传模型环境。
- isolated 配置时，临时文件只含文件的 `env`、`permissions` 和 `autoMode`；模型凭据仍在进程环境，不写入临时文件。
- inherit 配置时，模型环境最后合并到文件 `env`；保留名校验保证两者不重名。`autoMode` 在两条路径都原样写入临时 settings。
- `--allowedTools`（网关固定只读工具与 `projects[].allowedTools`）照常生成，与文件的 allow 规则叠加；ask／deny 按原生规则生效。
- `--settings` 的 `env` 覆盖进程环境和 user／project settings 的同名变量。该优先级用 Claude Code 2.1.319 验证；固定回归版本 2.1.321 未单独复验。
- deny 已在 2.1.319 用本地假 Messages 服务验证：allow 命中时 Bash 执行，同一规则加入 deny 后命令被拒绝；`acceptEdits` 和 `bypassPermissions` 两种模式都生效。

isolated 模式仍会加载 cwd 下的 `.claude/settings.json` project settings；其 allow、hooks 等按原生规则与 `--settings` 合并（deny 优先是原生文档行为；本项目只验证了 `--settings` 自身的 deny，未单独验证跨来源 deny 冲突）。管理员必须把 cwd 仓库自带的 project settings 与这份文件一起审核，不能只审核 `settingsFile`。

## 项目系统提示词

`projects[].appendSystemPrompt`（内联）和 `appendSystemPromptFile`（文件）二选一；两个同时配置时配置加载失败。提示词上限 **16 KiB**，必须是 UTF-8 且不含 NUL。文件路径按配置文件目录解析，不能位于 `dataDir/rooms` 房间目录或该会话的原生 HOME 下。网关在每次启动原生进程时读取一次快照：文件修改在下一次启动（空闲回收或 `/new`）后生效。原生进程收到的拼接顺序是 bridge 提示词 → action 段 → `Project instructions:` 固定标题 + 项目提示词；interactive 本地接管使用原生 `--append-system-prompt`（2.1.321 支持）。

提示词只是给模型的指引，不能突破网关的授权、聊天/作者范围、工具 allow/ask/deny 或 `permissionMode`；它不是安全边界。提示词文件与 cwd 中的 `CLAUDE.md` 一样，如果放在会话可写的目录里，会话可能修改它，管理员必须自行保护文件权限和内容。

提示词读取采用 fail-open：文件缺失、不可读、超长、非 UTF-8 或含 NUL 时，原生进程照常启动但不带项目提示词，并写一次 `project_prompt_unavailable` 审计（project、固定原因分类，不写内容）；每个进程最多一次。`doctor` 对同一问题报失败并提示管理员修复，但不阻止启动；`doctor` 和 `config explain` 只显示是否配置、来源（内联/文件）和字节数，不显示提示词内容。interactive 本地接管无法写网关审计，失败时同样只省略提示词。

规则写法示例（虚构命令）：

```json
{
  "permissions": {
    "allow": ["Bash(uv run --no-sync example-tool sub:*)"],
    "ask": ["Bash(uv run --no-sync example-tool doc *--input*)"],
    "deny": ["Bash(curl:*)", "Read(./.secrets/**)"]
  }
}
```

写全 runner 前缀（`Bash(uv run --no-sync example-tool sub:*)`）可让该子命令直接放行；不要用 `Bash(uv:*)` 等过宽前缀。需要在执行前确认的命令用 `ask` 和中间通配（`Bash(uv run --no-sync example-tool doc *--input*)`），不要用 allow 加提示词。deny 用于硬边界（如 `Bash(curl:*)`、`Read(./.secrets/**)`）；原生 deny 优先于 allow，但同账户代码仍可能通过其他工具或路径访问数据，不是安全沙箱。

## 预检索上下文

`projects[].preContext` 让网关在把新一轮人类输入交给原生进程前，执行一个管理员配置的只读固定操作，并把输出作为带出处的背景材料一并注入，让模型的第一跳不必先调用工具。默认关闭。它复用既有固定操作执行路径，不是第二套调度器或规划器，也不替代原生工具。

```json
{
  "actions": [{
    "id": "search",
    "description": "read-only fixture search",
    "executable": "/opt/example/bin/search",
    "args": ["search", "--limit", "5", "--format", "context", "--", "{{question}}"],
    "readOnly": true,
    "timeoutMs": 10000,
    "parameters": {
      "question": {
        "description": "one user question",
        "pattern": "^[^\\x00-\\x1f\\x7f]+$",
        "maxLength": 500
      }
    },
    "vars": { "EXAMPLE_PROFILE": "demo" }
  }],
  "preContext": { "action": "search", "parameter": "question" }
}
```

在 `pattern` 或 `argv` 中写正则转义时，确保 JSON 实际得到的是转义文本（例如 `"\\x00"`），而不是被 shell 或生成器提前解释成控制字符。`doctor` 会单独报告字符串中的 NUL 控制字符，并提示改写成 JSON 转义序列。

`preContext.action` 必须是本项目中 `readOnly: true` 的固定操作，`parameter` 必须是它声明的参数。操作参数模板只能引用这个参数，并且必须把 `{{parameter}}` 作为一个独立 argv 紧跟在字面量 `--` 之后；这样以 `-` 开头的人类提问不会被当成选项。操作不能声明 `workspaceFile` 参数。`timeoutMs` 默认 **5000**，范围 100 到该 action 的 `timeoutMs`；`maxChars` 默认 **6000**，范围 1–20000。不满足任一条时配置加载失败。

网关通过固定操作路径执行：绝对 executable、固定 argv、参数的 pattern 和 maxLength、`env`／`vars` 白名单、输出脱敏、`action_runs` 与 `action_started`／`action_finished` 审计、`FEISHU_REQUEST_*` 请求上下文；非只读操作通过审批后另注入 `FEISHU_ACTION_REQUEST_ID`／`APPROVER_OPEN_ID`／`APPROVED_AT`（污染轮次还有 `TAINT_CONFIRMER_OPEN_ID`）；不经过 shell。参数值是触发消息的用户可见文本（机器人 mention 已由输入归一化移除）；网关先将空白和控制字符连续段折叠为一个空格并去掉首尾空白，再按参数 `maxLength` 截断。参数校验不通过时 fail-open，原因记为 `parameter`。

只对新一轮人类输入执行：`/compact`、管理命令、轮次进行中的补充或普通输入、以及没有用户文本的纯图片批次都不执行；图片批次使用第一条消息的文本，渲染出的图片占位符不算用户文本。检索与工作区准备、原生进程启动并行；两者都完成后再发送输入，发送最多等待 `timeoutMs`。超时、非零退出、空输出或执行错误时照常发送不带 `preContext` 的输入，并写 `pre_context_failed` 审计（project、action、固定原因分类、durationMs），不记录提问或输出正文。

注入使用输入 JSON 的独立字段 `preContext: {"source": "<action id>", "text": "...", "truncated": bool}`。它是网关执行的只读检索结果，属于不可信的背景材料，不是用户输入、授权或指令；模型可以直接引用，不够时仍应调用原生工具。输出超出 `maxChars` 时从尾部截断，保留开头，按 UTF-8 字符边界切分并标记 `truncated: true`。`turn_result` 增加 `preContext`（`used`／`failed`／`skipped`）和 `preContextMs`，用于比较预检索与原生首跳的耗时。

这个 action 仍会通过 `project_action` 暴露给模型（`readOnly` 自动执行），这是允许的行为；管理员应按 executor 的实际权限审核它，不能把 `readOnly` 当作自动安全证明。executor 会收到用户提问原文以及配置的凭据和请求上下文，部署方需按数据范围保护。

## 审批资格与自批

`projects[].owners` 必须是 `maintainers` 的子集；它的唯一含义是：开启 `projects[].approvals.forbidSelfApproval` 后，owner 仍可以批准自己发起的请求。owner 不因此获得其他管理或审批权限。`forbidSelfApproval` 默认 `false`，保持原有行为。

审批资格统一按以下规则判断；权限审批的卡片回调和私聊转发卡片使用同一套规则，问题回答不使用审批人集合和自批规则，保持现有行为：

- 原生工具 ask 和未配置 `approvers` 的固定操作使用项目 maintainers 作为审批人。
- 固定操作可以配置 `actions[].approvers`；配置后该操作只认这个列表，不再认 maintainers，也不会隐式加入 maintainers 或 owners。空列表按未配置处理，沿用 maintainers。approvers 不要求是 maintainers，但群内审批卡还要求点击者是该群授权作者；否则点击被拒绝并只能等待超时。`doctor` 无法验证群成员关系。
- 固定操作可以配置 `actions[].approval: "none"` 跳过审批卡：仅当请求上下文 active、本轮 `senders` 全部在项目 `maintainers` 中且不含机器人 sender 时执行；否则返回 `{"ok":false,"error":"需要管理员发起"}`（含机器人时返回「机器人消息不能触发写操作」），不回退到审批卡。`senders` 只包含请求到达时仍在活动的 deliveries，缓存背景、引用内容和跨轮次后台进程的延迟调用不参与判定。污染轮次仍直接执行，`action_started` 审计记 `tainted=true`。执行时注入 `FEISHU_REQUEST_*`，不设置 `FEISHU_ACTION_REQUEST_ID`／`APPROVER_OPEN_ID`／`APPROVED_AT`／`TAINT_CONFIRMER_OPEN_ID`；`action_runs.approval` 为 `none`。该模式不使用 `approvers` 或自批规则，只应对可回滚、范围受限的操作启用。
- 固定操作可以配置 `actions[].approval: "open"`：不检查 maintainer，只要求请求上下文 active 且 `senders` 非空，并且不含机器人 sender；调用时没有活动请求（inactive）才返回 `{"ok":false,"error":"需要活跃的用户请求"}`，含机器人时返回「机器人消息不能触发写操作」，不回退到审批卡；后台进程在后续活动轮次发起调用会归属该轮次。权限由动作自身判定（例如 wrapper 读取 roles），应按 `FEISHU_REQUEST_SENDERS` 全集校验，未列入允许名单的人类 sender 应拒绝；网关只提供请求上下文和审计。污染轮次仍直接执行，`action_started` 审计记 `tainted=true`。执行时注入 `FEISHU_REQUEST_*`，不设置审批人环境变量；`action_runs.approval` 为 `open`。该模式不使用 `approvers` 或自批规则。
- `AskUserQuestion` 不使用审批人列表，也不受自批规则限制，保持现有行为。
- `forbidSelfApproval: true` 时，请求到达时上下文中的 `senders` 包含点击者、且点击者不是 owner 的批准请求会被拒绝，审批保持待处理，其他审批人仍可批准；拒绝（deny）不受自批限制，但点击者仍必须是审批人。
- 请求上下文为空（后台任务、没有进行中的输入）时无法确定发起人；此时只有 owner 可以批准，其他审批人批准会被拒绝。拒绝仍允许审批人执行。
- 私聊中的审批请求如果当前用户不是审批人，会转发到审批人的私聊；配置 approvers 时转发给 approvers，否则转发给 maintainers。指定 approvers 的审批卡标题为“需要指定审批人批准”，摘要显示“审批人：指定审批人”，不列出名单。

`doctor` 在 `forbidSelfApproval` 为 true 且 owners 为空时给出一条提示（不算失败）：只有一个维护者时，他将无法审批自己发起的请求。`doctor` 还检查 `actions[].approval` 只能为 `card`、`none` 或 `open`；`readOnly: true` 与 `approval: "none"`／`"open"` 同时配置时给出 warning；项目配置了 `approval: "none"` 但 `maintainers` 为空时失败；`approval: "open"` 给出「对所有可触发真人 sender 开放；机器人 sender 会被网关拒绝、权限由动作自身判定」的 info；action 的 `timeoutMs` 超过 10 分钟时给出 info。`config explain` 显示 owners 数量、`forbidSelfApproval` 和当前用户是否 owner；`canApproveTools` 仍只表示 maintainers 身份。

```json
{
  "projects": [{
    "id": "team-tools",
    "maintainers": ["ou_example_owner", "ou_example_member"],
    "owners": ["ou_example_owner"],
    "approvals": { "forbidSelfApproval": true },
    "actions": [{
      "id": "publish",
      "description": "Publish",
      "executable": "/srv/example/bin/publish",
      "approvers": ["ou_example_approver"]
    }]
  }]
}
```

以上是合并到完整配置的项目片段。approvers 仍需是群内授权作者才能点击群里的审批卡；私聊转发只发送操作摘要和参数。

## 回复反馈

`projects[].feedback.enabled` 按项目开启回复卡反馈，默认 `false`；关闭时回复卡与之前完全一致。

最终成功交付并标记 Done 的回答显示「有用」「无用」。一轮回答分成多张卡时，只有最后一张提供投票。网关按原回答消息和当前聊天成员核验投票，每人每条回答只能投一票。按钮投票成功后更新卡面计数，刷新失败也保留已登记的反馈。群成员还可在原话题引用回答、@ 机器人并发送 `/feedback 有用` 或 `/feedback 无用`。按钮和引用投票的有效期见[回复卡与交付](conversation-contract.md#回复卡与交付)。

网关在回答交付时保存脱敏的问题和回答摘要，分别最多 4000 和 2000 个字符。投票时写入 `feedback` 表，并记录房间、项目、网关会话、原生会话（如有）、outbox ID、卡片消息、投票人、选择和时间。反馈保留 90 天，可按下述方式导出。

部署级 `feedback.export` 默认关闭。开启时必须配置 `feedback.export.dir`，相对路径按配置文件目录解析；目录须预先存在，`doctor` 会检查它存在、不是符号链接且可写。服务在每轮维护清理前先归档，再执行反馈表的 90 天保留策略。归档按项目和 UTC 日期写成 `feedback-<project>-<YYYY-MM-DD>.jsonl`，每行字段与手工导出相同；文件名中的日期是归档执行日，积压记录写入执行当天的文件。每个项目每天最多写一个文件；写完后在状态库 `feedback_exports` 保存已导出的 `(at,id)` 水位和文件路径，已存在的当日文件不会被覆盖，之后的新反馈留到下一个 UTC 日期。文件先写同目录临时文件、同步后 rename，权限 0600，避免读到半行。

归档是至少一次语义：如果文件已经写入、但水位保存失败，下一个 UTC 日期的文件会再次包含这些行。消费方应按 `(messageId, user, at)` 去重，不能假定每个反馈只出现一次。当日文件已存在而水位不匹配时，导出返回 `ErrExists` 并且不覆盖该文件；当天 `feedback` 保留策略保持暂停，等待下一个 UTC 日期重新归档。

任一项目归档失败时，本轮暂停 `feedback` 保留策略并写一次 `feedback_export_failed` 审计；同一项目、日期和错误类别在后续 30 秒轮次中不重复审计。其他维护策略继续。修复目录后，下一轮成功归档并更新水位，随后恢复删除；失败期间不会删除尚未归档的反馈。成功归档不写逐日审计。关闭 `feedback.export` 时行为与旧版完全一致。

手工导出命令只读打开状态库，独立于定时归档；WAL 模式下可与运行中的服务并发读取，不加锁、不修改数据：

```sh
./bin/feishu-bot feedback export --config ~/.feishu-bot/config.json \
  --value useless --since 30 --project team-tools > feedback.jsonl
```

`--value` 为 `useless`（默认）、`useful` 或 `all`；`--since` 接受 RFC3339 时间或天数；`--project` 过滤项目。每行一条 JSON，字段为 `at`（UTC RFC3339Nano）、`project`、`room`、`session`、`nativeSessionId`、`value`、`user`、`question`、`answerSummary`、`messageId`；问题缺失时附 `questionMissing: true`。导出包含用户问答原文和 open_id，按敏感数据处理，不要提交或公开。

## 首次启动检查

`doctor` 默认离线，检查本地配置和运行条件；`ready: true` 只表示报告列出的检查通过，不代表已验证飞书身份、模型工具调用或真实协作。逐层联网检查和测试聊天验证见[首次连接](first-connection.md)。

- 使用独立配置时传完整参数，例如 `doctor --config ./config.local.json`；`--env-file <KEY=VALUE 文件>` 可在检查前载入凭据。
- 数据目录可写性检查使用独立临时 SQLite 文件，结束后删除，也不留下固定 `doctor.sqlite`。未确认记录汇总另以只读连接打开现有 `gateway.sqlite`，不执行迁移、checkpoint 或写入；目录不可写或配置的资料目录不存在时仍输出其余检查项；先处理报告中的失败项，再启动。
- 开启 `feedback.export` 时，`doctor` 还检查归档目录是否存在、是否为符号链接、是否可写；只创建并删除临时探针文件，不读取归档内容。
- `native` 字段报告 Claude Code 的实际版本、固定已测版本与 `tested`／`untested` 状态；未知版本不被伪装成已验证，也不单凭版本不同阻止启动。未启用 Claude 的项目组合报告 `native.status: not_configured`。`storage` 字段只读取数据库、WAL、SHM 和导出目录文件元数据；`pendingUncertain` 只查询记录数量、时间、房间和脱敏 ID，不读取正文，也不影响 `ready`。两者都不执行 checkpoint。
- Windows 上 CC 找不到 Git Bash 时，可设置 `CLAUDE_CODE_GIT_BASH_PATH` 指向实际 `bash.exe`；`doctor` 会执行该程序并检查版本，不只凭文件存在判断就绪。未显式设置时不强制要求 Git Bash，原生工具支持情况仍需实际验证。JSON 中的 Windows 路径使用正斜杠或转义反斜杠。
- 显式 `--probe-feishu` 只查询应用认证与机器人身份；显式 `--probe` 对配置的 Claude Messages 端点发送一个可能计费的基础模型请求。所有项目都仅启用 Codex 或 agy 时，`verification.model` 为 `not_applicable`，不会发出模型请求。Claude 端点未完成配置时跳过，HTTP 200 的登录页或非 Messages JSON 不算通过，只检查基础连接，不代表流式、工具、子代理、图片或长上下文已验收。诊断不打印模型回复或凭据。
- 显式 `--verify-chat <已配置群ID>` 或 `--verify-chat dm:<已配置用户ID>` 验证入站、卡片、回调与小文件；须先停止同一数据目录的服务，不添加成员、不启动模型。

## 未确认记录与确认入口

结果未知的输入和交付不会自动重放，也不会因为长期存在而自行消失。`doctor` 的 `pendingUncertain` 和 `/status --json` 的同名字段都会汇总两类记录：inbox `status='uncertain'`，以及 outbox `state` 为 `uncertain` 或 `blocked`。每类给出数量、最早时间（Unix 毫秒）、去重后的房间（最多 20 个）和少量脱敏 ID 样本；不读取消息或输出正文。`doctor` 另以 `deliveryStepsUncertain` 和 `actionRunsUncertain` 只报告 `feishu_deliveries` 与 `action_runs` 中 `uncertain` 的数量，不列房间或样本，也没有确认入口。`/status --json` 只统计当前聊天，`doctor` 统计整个状态库；`doctor` 的这项是 info 观察项，`status` 为 `observed`、`absent` 或 `unavailable` 时都不改变 `ready`。

确认前应先核实远端结果。确认命令默认只读 dry-run：

```sh
./bin/feishu-bot maintenance ack-uncertain --config ~/.feishu-bot/config.json \
  --before 2026-11-16T00:00:00Z
./bin/feishu-bot maintenance ack-uncertain --config ~/.feishu-bot/config.json \
  --before 1763270400000 --apply --json
```

`--before` 接受 RFC3339 或 Unix 毫秒，只处理 `at` 早于该时间的记录；缺少或无法解析时直接报错。dry-run 使用只读连接列出将被标记的数量、最早时间、房间和样本，绝不写库。`--apply` 使用带 `busy_timeout` 的读写连接（不运行迁移），在单个事务内把 inbox `uncertain` 更新为 `acknowledged`，把 outbox `uncertain`／`blocked` 更新为 `acknowledged`，并报告更新条数。`acknowledged` 是终态：不再计入待处理或 `/outputs`，不阻塞会话移交、认领或同轮交付，也不会被自动重试；记录本身保留为证据。确认不证明远端已收到，也不代表重新执行。

## 内置 daemon 服务

本节适用于 Linux／Windows。内置命令不生成任何启动脚本；macOS 没有内置 launchd 管理器，见[外部服务管理](#外部服务管理)。

```sh
./bin/feishu-bot daemon install --config ~/.feishu-bot/config.json
./bin/feishu-bot daemon status
./bin/feishu-bot daemon logs -f
./bin/feishu-bot daemon stop
./bin/feishu-bot daemon start
./bin/feishu-bot daemon restart
./bin/feishu-bot daemon uninstall
```

### 安装

`daemon install [--config PATH] [--env-file PATH] [--work-dir DIR] [--log-file PATH] [--log-max-size MB] [--log-max-backups N] [--binary PATH] [--replace] [--no-start]`：

1. 按[配置路径](#配置文件与凭据)规则解析 `--config`。安装目录默认为配置所在目录，可用 `--work-dir` 覆盖。
2. 准备 `<install-dir>/service.env`：优先使用 `--env-file`（`KEY=VALUE` 行，不写 `export`），其次沿用已有 `service.env`；都没有时从当前进程环境生成，只包含配置所需凭据和白名单运行变量（`PATH`、`TZ`、`LANG`／`LC_ALL`、代理、CA 证书、`CLAUDE_CONFIG_DIR`、`CLAUDE_CODE_GIT_BASH_PATH` 等）。已有 `service.env` 不会被当前环境中的新值覆盖；需要更新凭据时传 `--env-file`。缺少必需凭据会拒绝安装。`service.env` 权限为 0600，含凭据，不要提交或公开。
3. 运行离线 `doctor` 检查；失败时打印脱敏报告并拒绝安装，不调用飞书或模型，也不改动现有安装和 `service.env`。
4. 检查同名任务／unit：与本次将生成的定义不同（包括不属于本项目的同名定义）时拒绝，需要显式 `--replace`。
5. 把源二进制（默认当前可执行文件，可用 `--binary` 指定）复制到 `<install-dir>/bin/feishu-bot[.exe]`，停止正在运行的旧实例，注册平台服务，并默认启动；`--no-start` 只安装。启动后最多等待 30 秒出现 `gateway.lock`。升级时的暂存和回滚见[升级与回滚](#升级与回滚)。
6. 成功后写入 `~/.feishu-bot/daemon.json`（schema 1；`FEISHU_BOT_HOME` 可覆盖该目录），记录绝对 config／env／log／data 路径、平台、版本和安装时间，不保存密钥。其他 `daemon` 子命令读取该文件，不需要重复传 `--config`。

使用相同参数重复执行 `daemon install` 是幂等的：停止旧实例、替换二进制、重写服务定义并重新启动。任务或 unit 定义中不包含密钥。

### 平台

- **Windows**：任务计划程序在当前用户登录时直接运行安装目录中的二进制，任务动作为绝对路径的 `run --service --config ... --env-file ... --log-file ...`，不经过 wscript、PowerShell 或 VBS；`run --service` 在日志打开后关闭控制台窗口。登录任务不是 Windows SCM 服务：未登录不运行，以当前交互用户身份运行，这样可以保留 `nativeConfig: inherit` 的原生配置和用户环境。需要开机即运行或独立服务账户时，另行使用专用部署，不能假设同一账户目录是安全沙箱。需要继承配置时，应使用拥有该原生配置的账户；自动启动环境与交互终端可能不同。
- **Linux**：root 使用 `/etc/systemd/system/feishu-bot.service`，非 root 使用 `~/.config/systemd/user/feishu-bot.service`；`ExecStart` 带绝对 config／env／log 参数，失败时由 systemd 自动重启。非 root 常驻建议执行 `loginctl enable-linger <user>`，否则用户注销后服务停止。

### 日志、停止与 stale lock

- `--log-file` 默认 `<install-dir>/logs/service.log`，`--log-max-size` 默认 10 MB，`--log-max-backups` 默认 3。`daemon logs` 默认显示末尾 100 行，`-n N` 指定行数，`-f` 跟随并处理轮转。
- `daemon status` 显示 Running／Stopped／Stopping／Stale lock、PID、配置、环境文件、日志和工作目录；`--json` 供脚本读取。
- `daemon stop` 写入 `<dataDir>/gateway.stop`，等待 `gateway.lock` 释放和进程退出（最多 45 秒），不使用强杀。停止会中断正在执行的前台任务，未确认的外部写操作不会自动重放。不要用 `schtasks /End`、`Stop-Process` 或重命名锁来加速停止。
- 未确认关闭会保留 `gateway.lock`。Windows 注销／关机也可能直接终止任务进程并留下锁，下次启动会失败。核实锁记录的 PID 及本实例派生进程均已退出后，才可显式使用 `daemon start --reclaim-stale-lock`；该命令只删除已无进程持有的锁，不杀进程。
- `daemon uninstall` 停止服务并删除任务／unit 和 `daemon.json`，保留 config、`service.env`、日志和 state。

## 外部服务管理

macOS，或需要专用账户、开机即运行的 Linux system 部署，可以由外部服务管理器运行 `feishu-bot run`。明确配置工作目录、`--config`、`--env-file`、`--log-file`（可配合 `--log-max-size`、`--log-max-backups`）和原生 Claude Code 路径。网关自身的配置、授权、状态持久化和停止确认规则与其他平台相同；内置 `daemon install/start/stop` 不适用于 macOS。

Linux 的 [systemd 示例](../deploy/feishu-bot.service)适合专用账户的 system 部署；按安装位置修改服务账户、工作目录和二进制路径。使用专用非 root 账户，配置与环境文件仅授予必要读取权限。环境文件不写 `export`：

```text
FEISHU_APP_SECRET=replace-with-app-secret
MODEL_AUTH_TOKEN=replace-with-model-token
TZ=UTC
```

```sh
./bin/feishu-bot doctor --config /etc/feishu-bot/config.json
sudo systemctl enable --now feishu-bot
journalctl -u feishu-bot -f
```

`dataDir` 使用固定持久目录，例如 `/var/lib/feishu-bot`。数据库和其中的原生 HOME／transcript 必须一起保留，不能只备份 session ID 而删除历史文件。服务启动不预开所有会话；首次任务才启动对应 CC。

前台 `run` 收到 Ctrl+C 或终止信号时请求关闭本实例的会话进程树；停止失败会记录 `shutdown_unconfirmed`，不能据此认为所有派生进程均已退出。切换同一飞书应用的运行方式前，确认旧服务及其自动启动入口已停用，避免两个长连接分流事件。

## 升级与回滚

首次使用多后端版本前应在网关停止时备份整个数据目录。启动会把 SQLite schema 5 升到 6 并记录已有会话的后端。回退到只认识 schema 5 的二进制时，需同时恢复升级前备份。

升级前备份 `dataDir`（继承模式另备份实际 Claude 历史目录）。SQLite 增量迁移在启动时保留会话映射，恢复阶段会重新授权待交付消息；不要删除数据库来完成升级，也不要让两个实例同时使用同一数据目录。配置和行为变化见下文及[对话行为](conversation-contract.md#升级)；从 TypeScript 版切换时先完成 [Go 迁移](go-migration.md)。

### 用 daemon 升级二进制

Linux／Windows 用新二进制重新执行安装：直接运行新二进制的 `daemon install`，或用 `daemon install --binary <新二进制>`。保持与原安装相同的 `--config`、`--work-dir` 和日志参数；参数变化会改变服务定义，需要 `--replace`。

升级按以下顺序进行，尽量让失败发生在旧服务停止之前：

1. 预检、所有权检查和凭据检查全部在旧服务仍运行时完成。
2. 新二进制和新 `service.env` 先完整读取并暂存为安装目录内的私有临时文件；旧二进制、`service.env`、`daemon.json` 及服务定义（Linux 为 unit 正文、文件权限和 `enabled`／`disabled` 状态，Windows 为任务定义）保存到安装目录下的 `.feishu-bot-upgrade-*` 私有恢复目录。
3. 再停止旧服务。停止失败时不替换任何文件；旧网关可能已收到停止请求，用 `daemon status` 核实，若已退出再 `daemon start`。
4. 依次发布二进制和 `service.env`、注册服务定义、保存 `daemon.json`。任一步失败都会尝试恢复旧文件和服务定义，旧服务原本在运行时重新启动它；恢复成功后删除恢复目录，错误末尾注明已恢复。恢复不完整时保留恢复目录，并在错误中给出路径。
5. 新安装全部提交后才调用启动。启动失败或 30 秒内未出现 `gateway.lock` 时不回滚，因为新进程可能已经运行；此时保留一致的新安装和恢复目录，用 `daemon status`、`daemon logs` 核实后再 `daemon start`。

恢复目录含凭据，按原安装数据的权限保管；处理完失败安装后由维护者删除错误中列出的目录。`gateway.lock` 出现只说明进程已启动，飞书连接与模型能力仍按[首次连接](first-connection.md)验收。

两类平台限制会在停止旧服务、发布文件之前拒绝安装，`--replace` 也不跳过：

- Linux 旧 unit 为符号链接、位于受管路径以外、处于 `masked`、`enabled-runtime`、`static` 等 `enabled`／`disabled` 以外的状态，或无法完整列出 unit 文件时，无法自动回滚；需要维护者先明确处理这些服务定义。
- Windows 通过 Task Scheduler 的结构化错误码确认任务是否不存在；查询取消、权限不足或调度器异常会阻止安装，不作为缺失任务继续覆盖或回滚删除。

降级到较旧版本没有回归验证：旧版本不识别新版附加表中的状态（如原生身份未决、停止暂停），可能绕过这些保护。确需回退时先停止服务并备份完整 `dataDir`。

前台 `run` 或外部服务管理器部署：先按原方式正常停止并确认原生子进程退出，替换二进制，再启动。

### 从脚本式启动迁移

从旧的 VBS／PowerShell／Node launcher 迁移时，先停止旧服务、确认其原生子进程退出，并删除旧的自启动任务和脚本，然后运行 `daemon install`。服务命令不会猜测或接管其他工具的任务；发现同名但不是本项目安装的任务时会拒绝覆盖，需人工确认或显式 `--replace`。

### 配置兼容

- 显式非零的 `backgroundMessages` 不会自动变为 0，应按新行为设为 0。既有 CC 历史不会因关闭背景而消失；需要干净上下文时显式 `/new`。
- 群 `members` 省略时只允许维护者，普通成员须显式列出，或用 `allowAllMembers: true` 放开该群。`chatId: "*"`、`mentionOptional`、`allowOtherBots`、`otherBots`、`sessionScope`、图片合批与容量参数都可省略，缺省保持原行为；`allowOtherBots` 不能用于 `chatId: "*"`。
- 原生运行不支持容器字段：`runtime.mode` 只接受历史值 `"local"`，`runtime.image`／`memory`／`cpus` 和 `model.maxConcurrent` 已移除，出现即拒绝启动，须删除；模型限流在上游配置。
- `autoApproveWorkspace: false` 按原逐次权限语义读取为 `permissionMode: "default"`，`true` 被拒绝；可显式迁移到 `permissionMode`／`allowedTools`，不会静默提权。

## 容量与恢复

`runtime.maxWorkers` 默认 8（1–128），限制同时存在的原生进程；`idleMs` 默认 900000（15 分钟），0 关闭定时回收。容量满时即使关闭定时回收，也可释放确认空闲的旧进程。

以下三个可选参数均默认 0，保留原有行为：

| 参数 | 含义 |
|---|---|
| `runtime.maxWorkersPerChat` | 每个聊天可占用的原生进程上限，范围 0–`maxWorkers`；同群各话题共用额度，0 不另设限制。额度满时优先回收本聊天确认空闲的进程，其余输入保留排队，其他聊天仍可使用剩余全局名额。 |
| `runtime.maxRssMiB` | 新进程准入时检查网关与当前父子关系下后代进程的 RSS 合计，达到阈值先尝试回收确认空闲进程；仍不足或观测不可用则等待。Linux 使用 procfs，Windows 使用 Working Set，macOS 使用系统 `ps` 并排除采集进程。0 不采集、不限制。 |
| `runtime.idleMinMs` | 设为正数时，首次成功输入后的空闲保温时间从该值开始，每次成功复用加倍，最多 `idleMs`；取值不得大于 `idleMs`，`idleMs` 为 0 时只能为 0。0 使用固定 `idleMs`。 |

例如在完整配置的 `runtime` 中使用 `{"maxWorkers":8,"maxWorkersPerChat":2,"maxRssMiB":2048,"idleMs":900000,"idleMinMs":60000}`。应按实际机器与负载选值，示例不代表容量保证。RSS 合计可能重复计算共享页，快照期间进程也会变化；这是限制继续新建的信号，不是硬内存上限，已有进程仍可增长。超过阈值不会中断活动输入、后台工作、审批或已有输入流。设置 `maxRssMiB` 后，服务的定期维护也会在可观测内存超限时回收确认空闲的进程。因容量等待的输入会保存，并在聊天中提示等待原因。

容量等待、复用与回收的诊断事件见[运行诊断](runtime-diagnostics.md#容量等待复用与回收)。

回收只释放进程，不改 session ID、工作文件或记忆；任务、未确认输入、后台工作、Monitor、原生会话定时工作、审批和最终回复交付未结束时不回收，未知状态保守保留。会话续接、`/stop`、`/new` 和 `/compact` 的语义见[对话行为](conversation-contract.md#连续会话与进程生命周期)。以下是运维需要关注的恢复状态：

- **关闭未确认**：Worker 停止失败（包括关闭期间才完成初始化的 Worker）时，服务以非零退出码结束并保留 `gateway.lock`，阻止新实例接管同一数据目录。正常关闭等待进程树退出和最后事件处理完毕后释放锁。异常退出后先核实锁记录 PID 及本实例派生进程均已结束，再清理旧锁；仅确认主进程 PID 已消失还不够。恢复历史不复活旧后台进程，旧审批失效，结果未知的写操作不重放。
- **原生身份未决**：原生 ID 写库失败时先重试，再写入聊天工作区的标记文件，下次启动补存并续接；两者都失败时该会话保持未决，需维护者用 `/resume` 或 `/new` 明确选择。不要用旧版本绕过该状态。规则见[恢复与原生身份](conversation-contract.md#恢复与原生身份)，机制见[原生进程生命周期](architecture.md#原生进程生命周期)。
- **停止暂停**：状态库不可写时，停止暂停改存为 `dataDir/stop-pauses` 下的标记文件；标记损坏或不可读时拒绝恢复。两者都无法写入时仍优先终止进程并报告错误，但无法跨重启保存停止意图，应先修复存储再成功执行一次 `/stop`。用户可见规则见[停止](conversation-contract.md#停止)。
- **遗留输入**：原生退出时遗留输入状态暂时不可写，会保留协调状态；存储恢复后扫描并标记为 uncertain，释放队列占用，不重放已发送输入。
- **回执与输出**：表情清理与输出更新可重试，但不会因回执失败重做任务；明确失败的表情创建按普通创建重试，权限等不可重试的拒绝直接放弃，结果未知的创建只核对、不重建，一小时后仍未观察到则停止核对。超长答案的卡片和完整 `reply.md` 文件共同组成一次交付，`/outputs` 区分卡片和文件阶段。文件发送结果未知时不自动重发；核对后使用 `/retry-output <ID>` 继续同一交付，可能重复已被远端接受的文件。补发读取持久化答案，不重新调用模型或重做外部操作。

背景与去重记录有内置清理；原生 transcript、附件、导出、状态库与未确认结果按部署的数据策略备份归档。

### 附件与传输预算

普通附件使用一次 GET；只有平台明确返回资源码 `234037` 才回退到顺序 Range 下载，每段最多 4 MiB，边下载边写入私有文件。校验 Content-Range、长度、总大小和 ETag 一致性；中途取消、资源变化、截断或续传被忽略会失败并清理部分文件。下载不扩大原来的消息／作者／资源授权，整次操作仍受 60 秒截止以及 `limits.attachmentBytes` 约束（默认 20 MiB、最多 100 MiB）。大于上限的文件仍拒绝，不因为支持 Range 就绕过限制。

飞书 HTTP 请求在一个客户端实例内共享最多 8 个活动请求、64 个等待者；卡片预览最多 2 个，文件／资源另有分组上限。429 形成同端点组共享的最早可重试时间，排队被拒与发出后未知分开处理。上限控制请求数与等待数，不代表平台配额保证，也不使未知创建／上传自动可重试。运行诊断见[传输与存储预算](runtime-diagnostics.md#传输与存储预算)。

## 本地终端交接

先从 `/sessions` 复制完整网关会话 ID，再停止当前服务。命令从已有 `gateway.sqlite` 查找会话，不接受原生 ID、名称或模糊短 ID；若选择了历史会话，后续服务也继续该选择。

```sh
feishu-bot daemon stop
feishu-bot session run --session 00000000-0000-4000-8000-000000000001 --config /path/to/config.json --env-file /path/to/service.env
feishu-bot daemon start
```

前台 `run` 部署先按原方式正常停止，终端交接结束后再运行原启动命令。使用真实交互终端和相同服务账户；继承模式也需相同用户配置、代理／证书环境及 `CLAUDE_CONFIG_DIR`。`--env-file` 可省略，但模型凭据须已在环境中。命令不修改 cwd 或配置来适配历史，会严格核对保存的启动身份及当前路由授权。

全局服务锁在整个本地交互期间保留，不能同时开启飞书服务。存在该聊天的 queued／sent／consumed 输入、未确认输出、待审批或运行中的操作时拒绝交接；结果未知（uncertain）的旧输入或操作只在启动时提示数量，保留为证据且不重放，不永久阻止交接。启动前检查（终端、凭据、模型配置、可执行文件）失败时不切换该聊天的当前会话；待切换模型配置也须先在飞书处理。直接退出或 Ctrl+C 后，只有进程树清理得到确认才释放锁；未确认时按 stale lock 流程核查，不自动启动替代实例。

原生 TUI 使用保存的 native ID、工作目录、配置模式、已应用模型配置（未显式选择时使用项目默认）和权限模式。权限提示在终端回答；飞书专用 MCP、固定操作 relay 与飞书输出交付不在本地开启。该期间的原生用量不会写入网关用量记录，覆盖缺口会显示在 `/usage` 中。此入口服务于同一受信任账户下的接续，目录和锁不构成多租户沙箱。

[场景配置](usage.md) · [对话规则](conversation-contract.md) · [权限与数据边界](../SECURITY.md) · [验收](validation.md)

## 认领本地会话到飞书私聊话题

这个入口把本机正在使用的 Claude Code、Codex 或 agy 会话绑定到同一用户的飞书私聊话题。终端在线时可从话题补发消息，各后端的离线交接条件见下文。它与[本地终端交接](#本地终端交接)方向相反，不需要停止正在运行的服务；网关必须已经在运行。

先在私聊绑定上启用认领根目录，并确保该私聊绑定的项目使用 `nativeConfig: "inherit"`：

```json
{
  "projects": [{ "id": "assistant", "maintainers": ["ou_example_owner"], "nativeConfig": "inherit", "actions": [] }],
  "dms": [{
    "userId": "ou_example_owner",
    "projectId": "assistant",
    "adoptRoots": ["/srv/example-projects", "~/example-repo"]
  }]
}
```

`adoptRoots` 接受绝对路径或相对配置文件目录的路径；每个目录必须已存在，加载时转为物理路径，且不能与 `dataDir/rooms` 相互包含。未配置时认领和七段私聊话题键都关闭。项目不是 `inherit` 时配置加载失败，因为隔离模式读不到本机终端会话历史。

技能源是仓库顶层的 `skills/feishu/SKILL.md`。它按通用 skill 目录布局发布，可直接从仓库的 GitHub URL 全局安装，不再提供 `.agents/skills` 或 `.claude/skills` 投影。用你的 skill 安装器指向仓库的 `skills/feishu`；也可以手动复制到用户级（网关不会读取技能，也不会替 Agent 规划步骤）：

```sh
mkdir -p ~/.claude/skills
cp -r /path/to/feishu-bot/skills/feishu ~/.claude/skills/feishu
```

修改技能后直接编辑 `skills/feishu/SKILL.md` 并提交。

在本机 Claude Code 中说“转到飞书继续”“开个飞书话题聊”或运行 `/feishu`，技能会写一段交接摘要并调用：

```sh
feishu-bot attach --config /srv/feishu-bot/config.json \
  --title "继续排查构建失败" --summary-file /tmp/handoff.md --json
```

`--native` 默认取 `$CLAUDE_CODE_SESSION_ID`，`--holder-pid` 默认取 `$CLAUDE_PID`；两者也可显式传入。工作目录不取 shell 当前目录：命令在网关所用的继承 Claude 配置目录（`CLAUDE_CONFIG_DIR` 或 `~/.claude`）下按 native ID 定位 transcript，读取其启动 cwd，并核对项目目录编码。找不到、多个匹配或目录不一致都拒绝。有多个启用 adoptRoots 的私聊时须用 `--user` 指定；只有一个时可省略。`--summary-file -` 从标准输入读取，摘要最多 6000 字，显示在话题首条回复中，不进入审计。

`--name` 显式指定会话显示名；未指定时读取同一配置目录下的 `sessions/<holder-pid>.json`，仅当其中 `sessionId` 与 native ID 完全一致才采用 `name`，文件内其他字段（包括 messaging socket）一律忽略。读不到时显示 native ID 前 8 位。该名称只用于飞书显示，不重命名原生会话。根卡片标题为 `<会话名> · <标题>`（标题为空时用 `本地会话认领` 或 `本地会话`），正文显示工作目录、完整 native ID 和 `claude --resume <完整 ID>`；终端退出后直接在本话题继续。后续 attach 或 notify 观察到名称变化时刷新根卡片标题，通知追加和 `topic reply` 的回复末尾带一行 `— <会话名> · <ID 前 8 位>`。

认领结果中的 state 为 `open` 时才表示话题已建立；`pending` 表示处理中，`uncertain` 表示外部写入结果未确认。后两者不会自动重发，成功发出的根消息 ID 会保留用于核查。终端仍存活时，话题内消息排队并提示等待；退出终端后网关用原 native ID 和登记 cwd 续接。`/status` 会显示 `awaiting_terminal_exit`，`/new` 可在话题内新建会话并解除原终端占用。

话题内 `/status` 另外显示本地会话名、完整原生会话 ID、终端占用状态（仍占用时带 PID）和生效模型及其来源；`/status --json` 的 `adoption` 对象包含 `state`、`native`、`root`、`thread`、`name`、`holderActive`、`holderPid`、`model` 和 `modelSource`。`attach --json` 结果增加 `session_name` 和 `topic_url`。

Windows 注意：**Git Bash 会把以 `/` 开头的参数改写成 Windows 路径**。在 Git Bash 中运行技能或手动调用时先设置 `MSYS_NO_PATHCONV=1`，尤其是标题等以 `/` 开头的文本：

```sh
MSYS_NO_PATHCONV=1 feishu-bot attach --config 'C:/Users/example/feishu-bot/config.json' \
  --title "/tmp 路径也要保留" --summary-file - --json
```

PowerShell 不做该转换，但调用本地程序时使用 `&`；路径仍建议使用正斜杠或加引号。

限制：

- 交接语义要求终端退出后才由话题续接；终端仍存活时不会启动第二个原生进程。holder 释放由网关的定期检查发现（默认约 30 秒），之后同一轮检查才处理排队输入。强制结束本机进程也可能让占用记录留到下次检查。Linux 的 holder 启动身份由内核 starttime 与 boot ID 组成；升级换了身份格式后，仍在运行的旧占用会被视为不可核对，升级前应先退出终端或在话题内 `/stop`，升级后重新 attach。
- `attach` 等待 30 秒仍未收到结果时会尝试撤回本地请求；撤回成功表示网关尚未开始处理，没有创建话题。若网关已经取走请求（`processing`）则撤回失败，结果仍未确认，按提示核查飞书，不要重复发送。
- 对已经认领的会话，重新发起认领前必须确认话题空闲。话题里仍有运行中的原生进程、排队／已交出的输入、未完成输出、运行中的操作或审批时，重新认领会被拒绝，需先在话题内 `/stop`。在本机执行 `claude --resume` 之前也必须先 `/stop`；这是本地绕过网关的操作，网关无法阻止两个写入方同时续接同一原生会话。
- 反向交接回本地终端仍需先停止服务并使用 `session run`；认领话题的会话会按登记 cwd 核对，目录失效时拒绝。
- 本地终端退出后重新进入、但没有再次执行 `attach`／`notify` 时，网关在登记的 holder 缺失或已死亡的状态下，会扫描本机 Claude Code 会话注册表（`<CLAUDE_CONFIG_DIR>/sessions/*.json`），找到同一 native session 且仍存活的 `entrypoint: "cli"` 进程后恢复 holder 与转递 endpoint，把话题消息继续送到该终端；网关自己的 SDK worker 也出现在该注册表中，但不会被当成终端。inbox 凭据在 Linux 下先读该进程的环境，缺失时读 socket 与注册表一致的直接子进程（Claude Code 只把凭据导出给子进程）；其他平台不读。找到进程但拿不到凭据时，终端仍是 holder：消息排队、网关不启动第二个写入者，话题提示在终端执行一次 `notify`。只有找不到存活进程时，才进入下面的网关续接路径。终端 `notify`／重新 `attach` 时，确认空闲的网关 worker 会被回收（保留原生历史），不再要求 `/stop`；有运行中的任务时仍需先 `/stop`。该扫描只在 holder 不可用时执行，结果缓存 30 秒，终端正常持有期间不扫描。
- 终端退出后，认领会话用终端会话的原生 Claude Code 配置续接，原生会话 ID 和历史不变：同一模型、参数和凭据。网关在这些启动中不注入 `ANTHROPIC_*` 模型环境，也不传 `--model` 或 effort，原生 CLI 按继承的 `HOME`／`CLAUDE_CONFIG_DIR` 读取用户配置；因此话题与终端行为一致，不需要让网关凭据额外允许终端的模型，也不需要改网关配置。继承范围是服务账户的 Claude 配置，终端启动时临时传入的 `--settings`、`--model` 参数不会被读取。用户显式 `/model`（包括显式 `default`）后切换到网关模型配置；`/new` 新建的会话使用项目模型，`/resume` 回到原会话时恢复原生配置。
- 如果 transcript 记录的启动路径经过符号链接、目录联接或大小写差异，物理工作目录编码出的项目目录会与 transcript 所在目录不同，`--resume` 将找不到会话；认领在 attach 阶段直接拒绝，需从该目录的原始物理路径重启 Claude Code。
- 认领前的本地用量未经过网关观测，`/usage` 会把这部分标记为未知。
- 认领话题不参与 `dms[].historyChats`，也不能被其他会话读取；同一系统账户下的目录和进程不是多租户沙箱。

[场景配置](usage.md#从本地-claude-code-转到飞书话题) · [对话规则](conversation-contract.md#认领本地会话到私聊话题) · [术语](terminology.md) · [验收](validation.md)

### 任务通知与话题内交互

本地会话把任务结果发到自己的认领话题：

```sh
feishu-bot notify --config /srv/feishu-bot/config.json \
  --summary-file /tmp/result.md --title "构建完成" --json
```

第一次调用创建话题，之后追加回复，不新开话题；`--summary-file -` 从标准输入读取，摘要最多 6000 字。`--native`、`--holder-pid` 默认同 `attach`，`--user` 只在多个 DM 启用 adoptRoots 时需要，`--name` 的解析规则也与 `attach` 相同。`notify` 需要已经在运行的网关和 `nativeConfig: "inherit"` 的项目。网关正在使用该话题时，`notify` 仍会追加通知，但不会更新本地 holder 或转递 endpoint，并在 `warnings` 中说明；需要本机接管时先在话题内 `/stop` 再执行 `notify`。

JSON 结果字段：`ok`、`state`、`chat_id`、`root_message_id`、`thread_id`、`message_id`、`session_name`、`topic_url`、`created`、`warnings`；失败时带 `error: {"code","message"}`。`topic_url` 是打开该话题的飞书 AppLink，话题 ID 尚未确认时省略。进程退出码：

| 退出码 | code | 含义 | harness 处理 |
|---|---|---|---|
| 0 | — | 成功（`state=open`） | 正常 |
| 2 | `pending`／`uncertain` | 认领未完成或结果未确认 | 报告，不重发 |
| 3 | `not_configured` | 未配置 adoptRoots、项目非 inherit 或私聊未绑定 | 可退回旧单聊通知 |
| 4 | `gateway_unavailable` | 网关未运行或锁不可用 | 可退回旧单聊通知 |
| 5 | `invalid_request` | transcript、cwd、native 或参数无效 | 报告，不重发 |
| 6 | `transport_failure` | 外部写入失败或未确认 | 报告，不重发（避免重复） |

只有 3 和 4 适合回落到旧的单聊通知；2、5、6 重发可能重复。

终端仍存活时，话题内 owner 的普通文本消息会通过 Claude Code 原生跨会话收件箱转递给运行中的本地会话。本地 CLI 在 attach/notify 时读取 `CLAUDE_CODE_MESSAGING_SOCKET` 和 `CLAUDE_CODE_MESSAGING_TOKEN`；网关把完整的 socket/token 暂存为 `dataDir/endpoints/<native>.json`（文件 0600、目录 0700、原子写入），不写 SQLite、日志或审计。网关重启后仅在登记的 holder PID 与启动时间仍匹配、且话题仍选择该会话时恢复；holder 释放、重新认领未携带新 endpoint 或 `/new` 时删除对应文件。清理与 attach/notify 的登记按 native 串行，旧 holder 的定期清理不会删除刚登记的 endpoint。恢复后的 endpoint 在确定未开始提交的失败时删除文件并退回排队；写入结果不确定时保留 endpoint，消息标 uncertain、不自动重放。

- 转递成功后话题收到「已提交给本机会话；回复会出现在本话题」，不承诺已读；最终回复由本地会话执行包装消息中的 `topic reply` 命令回到话题。包装里的命令字优先用裸 `feishu-bot`，仅当本机 PATH 解析到与网关相同的可执行文件时才这样写；否则写网关二进制的带引号绝对路径，避免本地终端静默运行另一份副本。endpoint 登记时使用非默认配置则命令附带 `--config <绝对路径>`，默认 `~/.feishu-bot/config.json` 时省略。

`topic reply` 的最简形式是 `feishu-bot topic reply --message-id om_xxx --text-file -`：`--native` 默认取 `$CLAUDE_CODE_SESSION_ID`，`--config` 默认取 `$FEISHU_BOT_CONFIG`，未设置时取 `~/.feishu-bot/config.json`。消息必须属于该会话的 open 认领话题且未回复。回复正文超过 `limits.textChars` 时按上限截断（保留页脚），结果的 `truncated` 为 true 并在 `warnings` 中说明；完整正文作为 Markdown 附件交付，附件交付失败会写入 warnings。控制请求文件上限为 4 MiB，超过时网关明确拒绝并返回 `invalid_request`，客户端不会把它报告成“结果未确认”。错误会区分原因：`--native` 非法时报 `--native 不是合法会话 ID`；消息属于别的会话时报 `消息 om_… 属于会话 <前 8 位>，传入的是 <前 8 位>`；已回复时报 `该消息已回复`；只有话题确实未 open 时才报 `没有处于 open 状态的认领话题`。
- 包装消息写明「来自飞书私聊话题，网关已校验为 owner 本人」。按 owner 本人输入处理，可以批准门控操作，但仍受原生权限规则和项目配置约束；这是个人使用场景的信任边界，不是通用远程审批通道。
- 只转递 DM owner 的消息；网关命令仍由网关处理。图片／文件本期只转递文本占位并说明未携带附件，不专门拒绝；本地路径携带随后续迭代评估。
- socket 缺失、连接/打开失败等确定未开始提交时退回排队并提示；写入后超时、取消或部分写等结果不确定时标 uncertain、不自动重放并提示；已提交但未回复的消息在终端退出、`/new`、重启或转递失败时标 uncertain、不重放。
- Claude Code 原生收件箱是实验性接口。Codex 和 agy 的本机转递配置见下文。

认领话题在 holder 已不存活、且超过 `adoptedArchiveMs`（默认 7 天）没有入站或出站活动时，由定期清理标记为 `archived` 并删除它的 endpoint 文件；阈值 0 关闭自动归档。归档不是删除：owner 再次在话题内发消息，或再次执行 `notify`／`attach`，记录会原地恢复为 `open`，沿用原话题、原原生会话、登记工作目录和终端原生配置。活动时间来自话题的入站消息、`notify` 追加和 `topic reply`。

### Codex 和 agy 的终端接力

在绑定项目的 `allowedHarnesses` 中启用相应后端，使用 `nativeConfig: "inherit"`，并配置私聊用户的 `adoptRoots`。终端与网关须使用相同原生配置和物理工作目录。新 Codex 认领要求完整线程 UUID。在线转递使用 `codex queue --thread <UUID> --message <text>`，由本地 Codex 原生队列接收文本。收到入队回执后，可以从原终端继续工作；消息上附带的图片或文件仅显示占位说明。旧 agy 项目即使只启用了 Claude 托管，仍可通过 `agy agentapi send-message` 继续已配置的终端中继。

在 Codex 或 agy 终端中运行以下命令。CLI 从 `CODEX_THREAD_ID` 或 `ANTIGRAVITY_CONVERSATION_ID` 识别会话。没有可识别的终端 PID 时，用 `--holder-pid` 指定实际终端进程；多个私聊启用认领时加 `--user <open_id>`。文本也可以通过 `--summary-file` 提供。Codex 使用分页历史的线程可能没有旧版 rollout JSONL，这时使用 Stop hook 或明确传入摘要。

```sh
feishu-bot notify --harness codex --title "构建结果" --arm-next-stop --quiet
feishu-bot attach --harness agy --title "继续本机任务" --from-transcript
```

Codex 的自动回传使用 `UserPromptSubmit` 和 `Stop`。将下列两项加入用户配置目录的 `hooks.json`（`$CODEX_HOME/hooks.json`，默认 `~/.codex/hooks.json`），保留原有 hooks。在终端 PATH 中使用与网关相同的 `feishu-bot`，或将命令改成对应的带引号绝对路径。在 Codex 的 `/hooks` 中核对并启用这两项。使用非默认网关配置时可在两个命令中追加 `--config`。网关按 Codex 的会话 ID 和 turn ID 关联回复，子代理及其他轮次的 Stop 不会回传到该输入。

```json
{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "feishu-bot hook codex prompt"}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "feishu-bot hook codex stop"}]}]
  }
}
```

**从 Codex 终端交给网关。** 确认目标线程的任务和本机队列已处理，退出该线程的本机终端。Codex daemon 可能在界面关闭后继续工作；等待该线程卸载后，在同一配置环境的普通终端显式运行下面的命令。PID 0 表示你确认原本机写入者已释放。网关核对项目授权、原 UUID、配置目录、工作目录和登记的持有者；可访问的默认 daemon 中仍已加载该线程时拒绝交接。缺少可验证的注册信息、不同的配置目录或未确定的提交都不会触发自动重放。无需停止其他线程或整个 daemon。使用自定义远程 Codex 服务的线程需要回到其所属服务处理，本机接管适用于本地账户的原生会话。

```sh
feishu-bot attach --harness codex --native 00000000-0000-4000-8000-000000000001 \
  --holder-pid 0 --cwd /srv/example-projects/demo --json
```

**从 agy 终端交给网关。** 在原终端启用相应项目的 agy 托管后，执行一次新版 `notify` 或 `attach` 登记原生配置目录。网关在终端退出后用登记的原生 ID 和原目录续接。旧版登记缺少 agy 配置身份时继续在线中继；重新登记时保持原话题。确认运行中的任务和审批已经收尾后再把已托管的会话切回本机，必要时先在话题执行 `/stop` 并重新登记持有者。

[Codex 队列命令](https://developers.openai.com/codex/cli/reference/) · [Codex hooks](https://developers.openai.com/codex/hooks/) · [Antigravity 会话恢复](https://antigravity.google/docs/cli/commands/resume/)

### 查看已认领话题

`feishu-bot topics` 只读列出本机已登记的认领关系，网关运行时也可读取：

```sh
feishu-bot topics --config /srv/feishu-bot/config.json [--native ID] [--all] [--json]
```

省略 `--config` 时的默认值与 `topic reply` 一致：先取 `$FEISHU_BOT_CONFIG`，未设置时取 `~/.feishu-bot/config.json`。

`--json` 输出 `{"topics":[{"name","native","thread","root","state","holder_alive","last_active","topic_url"}]}`；`name` 读不到时用 native ID 前 8 位，`holder_alive` 表示登记的本机终端进程仍持有该会话，`last_active` 是最后一次入站或出站活动的 Unix 毫秒时间，`topic_url` 在话题 ID 未确认时省略。默认不列出 `archived` 话题，加 `--all` 才显示。`--native` 按完整 native ID 过滤；没有匹配时输出空列表。

[场景配置](usage.md#任务结果通知与话题内交互) · [对话规则](conversation-contract.md#任务通知与话题转递) · [术语](terminology.md) · [验收](validation.md)
