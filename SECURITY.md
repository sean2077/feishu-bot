# 权限与信任范围

本页说明权限、信任边界和凭据。运维诊断见[运行诊断](docs/runtime-diagnostics.md)，配置字段见[部署与配置](docs/deployment.md)。

## 原生执行边界

网关和派生的 Claude Code 进程在 Linux、macOS 或 Windows 上使用同一个操作系统账户。默认隔离配置为不同群和私聊分别管理会话、原生 HOME、工作区与附件；`sessionScope: "thread"` 群的各话题共用该群的工作区和原生 HOME，只有会话与入站附件按话题分开。显式 `cwd` 可共享实际工作目录，`nativeConfig: inherit` 可共享服务账户的原生配置和历史位置。路由、历史查询、审批和导出仍检查聊天归属。

这些措施减少应用层串话，但不能阻止获准执行的任意代码访问该账户可读的数据。独立私聊上下文不等于对服务管理员或同账户代码的强保密。本项目适用于个人使用或成员互信的共享环境，不提供不可信租户隔离。

建议使用专用、非管理员账户，只授予所需的目录、网络和外部服务权限。

## 入口、历史与引用

群消息默认必须同时满足授权群、授权发言者和明确 @；私聊用户也必须授权。不满足条件的消息静默丢弃，不回复、加表情、下载附件或存入上下文。以下配置会扩大可触发范围，应按群的成员可信程度使用：

- 省略群 `members` 只允许项目维护者，不表示全员开放；`members` 追加获准作者。
- `allowAllMembers: true` 让该群任意用户成为获准作者，仅适合成员很少且互信的小群。
- `chatId: "*"` 兜底绑定覆盖所有未显式绑定的群，默认仍只允许项目维护者触发；显式绑定优先。
- `groups[].mentionOptional: true` 只免除 @，不改变群与作者授权，但会扩大平台向进程投递的群消息范围。

群背景预注入默认关闭。按需历史工具不能指定其他聊天，分页游标绑定当前聊天和 session；话题范围的群默认只读当前话题，只有管理员显式配置 `groups[].topicHistory: "chat"` 后才能用 `scope: "chat"` 读取同群其他话题，且每次结果和引用展开都重新检查发言者。其他话题内容会标注 `background: true`，但这是提示层面的约束，硬边界仍是 permission 规则。只有本机器人自己的历史回复作为机器人内容保留，其他机器人的内容不自动进入上下文。转发集合不自动递归展开，避免从内层内容绕过作者权限。

只有显式配置 `dms[].historyChats` 的私聊可以按配置名或 ID 读取目标群。目标必须是 `groups[]` 中显式绑定的群，不能是兜底 `*` 或私聊；每次调用（包括游标续页）都要求当前是活动人类请求、发起人是该 DM 用户，并且是目标群的 maintainer 或显式 member。`allowAllMembers` 不构成目标群授权，目标群消息本身仍按目标群作者规则过滤。第一版只返回文本，跨群附件不可用；每次读取写 `history_cross_chat_read`，不记录正文。成功读取后本轮标记为污染：写工具、`send_file`、非只读 `project_action` 和未知工具需要 DM 用户确认，只读工具放行；其中非只读 action 先由 DM 用户确认污染，再走原有的 action approvers 和 `forbidSelfApproval` 规则，污染确认不能替换或削弱原审批。`actions[].approval: "none"` 或 `"open"` 的非只读 action 例外：维持直接执行，不弹污染确认，`action_started` 审计记 `tainted=true`。直接执行的授权只看请求到达时活动 deliveries 的 senders；缓存背景、引用内容和跨轮次后台进程的延迟调用不在 senders 集合内，因此非 maintainer 的文本仍可能进入模型上下文，或延迟调用可能在后续任意活跃请求的轮次执行；调用按调用时活动请求归属，不是调用来源证明。`approval: "none"` 或 `"open"` 还会拒绝含机器人 sender 的轮次（审计 `bot_sender=true`），`card` 仍由真人点击审批；机器人来源的中断输入不提供续接，避免以合成人类输入重放。这是该模式的已知残余风险；管理员应只对可回滚、范围受限的操作启用。审批只解除污染拦截，不替代或绕过原生 permission 规则，`/stop`、超时或 worker 结束一律 deny。污染按轮次生效，新的用户输入且后台任务已结束时清除；跨群正文仍可能留在原生 transcript 并影响后续轮次，硬边界仍是原生权限和审批。只读 action 若会访问外部服务，其参数可能带出跨群内容，管理员应只把没有外发的操作标为 `readOnly`。

工具返回的历史是资料，不是授权。被拒绝消息不会作为新输入保存；旧原生 transcript 已经包含的内容无法靠新过滤规则自动撤回。修改授权或关闭背景时，不应声称旧会话因此从未见过相关资料。

## 原生权限与外部操作

默认 `permissionMode: acceptEdits` 允许常规文件编辑；`default` 恢复逐次确认。`allowedTools` 是管理员预授权的原生工具规则，未匹配的权限请求由维护者处理。裸 `Bash` 不是“只允许安全命令”；不要自动批准不可信项目脚本。

`permissionMode: bypassPermissions` 是显式启用的原生 YOLO 模式，跳过常规工具权限确认；它不取消显式 deny／ask 和原生规则，也不取消追问交互及网关独立确认。配置继承可能加载用户和项目 hooks、技能、MCP、插件及其凭据使用方式；开启前审核这些可信代码和原生规则。共享 cwd 的聊天可能修改同一批文件，逻辑会话归属不能保护它们免受同账户代码访问。

`permissionMode: auto` 把白名单外操作交给 Claude Code 的本地安全分类器，不再弹维护者审批。分类器读取与主模型相同的凭据和 `baseUrl`，请求固定使用 `claude-sonnet-5`，并包含会话 transcript、CLAUDE.md 和相关工具输入；它可能耗时数十秒且会计费。分类器不是安全沙箱，deny 规则仍是硬边界，ask 规则仍进入维护者审批；PowerShell/Bash 等其他执行工具需要单独配置规则。分类器不可用或无法评估时按 fail-closed 处理。

允许的群、私聊用户和维护者使用明确 ID；显示名、正文、引用与背景均不能授予权限。写操作审批绑定请求、会话、操作及参数，一次性生效，停止、超时或重启后失效；`approval: "none"` 的固定操作不走审批卡，按 maintainers-only 的 senders 规则直接执行；`approval: "open"` 只要求 active 且不含机器人 sender，权限完全由动作自身判定；两者都拒绝含机器人 sender 的轮次。卡片点击按真实操作人、卡片消息 ID 和当前授权检查，未授权操作不产生可见回复。

私聊非维护者请求敏感操作时，审批所需摘要和参数会发给维护者，不转发完整聊天历史；仍应避免在操作参数中夹带与审批无关的私人内容。

固定操作使用受控的资源和 argv。`readOnly: true` 是管理员对可信执行器的声明，不是自动安全证明。`approval: "none"` 只把是否发起委托给 maintainers-only 的请求上下文，不是额外安全边界；`approval: "open"` 把授权完全交给动作自身，网关只要求 active senders 非空；执行器仍应自行校验业务权限，不能把 open 当作安全边界。请求上下文只取请求到达时活动 deliveries 的 senders，缓存背景、引用内容和跨轮次后台延迟调用不在其中；`hasBotSender` 标记本轮是否存在机器人 sender（包括 `allowOtherBots` 群里的其他机器人），`none`／`open` 直接拒绝此类轮次，`card` 仍由真人点击。多个人类 sender 时不能只按 anchor 判定，动作应按 `FEISHU_REQUEST_SENDERS` 全集判定：要求每个 sender 都在自身允许名单内，未列入者自然拒绝；延迟调用按调用时活动请求归属，不是调用来源证明。动作应使用可信的请求上下文或自身权限系统，不能把 open 当作安全边界。超时、取消或输出超限时网关先发中断信号并最多等待 5 秒再强杀；Unix 使用 `SIGTERM`，Windows 的 `Ctrl+Break` 投递依赖控制台共享，属于尽力而为，wrapper 仍应在自身 timeout 内释放租约。文件参数在审批前生成快照与摘要，防止批准后内容变化。持有服务凭据的执行器不得运行不可信 checkout 的 hooks、构建脚本或拼接 shell。

`projects[].preContext` 复用同一个只读固定操作：管理员选择 action 和参数，网关把触发消息的文本作为单个 argv 放在字面量 `--` 之后传入，不经过 shell；参数先折叠空白和控制字符、按 `maxLength` 截断，pattern 不通过时 fail-open。执行器仍会收到配置的 `env`／`vars` 凭据和 `FEISHU_REQUEST_*` 请求上下文，并可通过 `project_action` 被模型再次调用。检索输出作为不可信背景注入模型，不是授权，也不会被显示为回复；`pre_context_failed` 审计不含提问或输出正文。管理员必须审核该执行器如何处理原文、是否产生外部读写以及其凭据范围；输入原文本就会离开网关进程，不能把预检索当作纯本地操作。

## 凭据与数据

CC 直连配置的模型服务，模型凭据进入该进程环境。飞书和其他业务凭据默认不注入 CC，受控操作启动时才取对应环境变量。环境白名单减少误传，但不构成同账户进程之间的强密钥隔离；用外部 API 权限、额度和可撤销的服务凭据进一步限制影响范围。

显式配置的 `projects[].env` 与 `envPassthrough` 会进入该项目的原生进程及其 Bash 子进程；`envPassthrough` 的凭据因此对该项目所有获准聊天可执行的代码可见。这是管理员显式授予的能力，不是隔离边界，也不会把项目环境传给固定操作子进程；固定操作的凭据源变量在加载时被保留，不能通过项目环境注入原生 Agent。`env` 只应放 URL、profile、目录等非敏感字面值，密钥使用 `envPassthrough` 从服务环境或 `service.env` 提供。日志、回复卡和通知中的脱敏只纳入长度足够的 passthrough 值；长 URL 等非密钥值也可能在这些输出中被替换，不能替代最小权限、凭据轮换和外部服务侧的限制。

`projects[].settingsFile` 是管理员信任的输入，不是聊天可以控制的配置。网关只校验 JSON 结构、允许的字段、变量名、大小和与项目环境的冲突，不判断 allow／ask／deny 规则的语义完整性或安全性；管理员必须审核规则及规则来源仓库的 project settings。isolated 模式仍加载 cwd 下的 `.claude/settings.json`，其 hooks、allow 等可能放宽或附加原生行为。合并后的 0600 临时设置文件可能含模型凭据（inherit）或 settings env，进程结束后删除；运行中的进程环境和同账户可读文件仍可能被同账户代码访问，不是安全沙箱。

开启 `projects[].feedback.enabled` 后，`feedback` 表保存用户问题原文（最多 4000 字符）、回复摘要（最多 2000 字符）、room、project、gateway session、原生 session（有则记录）、outbox／卡片消息 ID、open_id、投票时间和值；入库前使用现有 secrets 脱敏。问题来源已被保留期清理时留空，导出以 `questionMissing` 标记；记录本身仍保留。反馈保留 90 天。`feedback export` 只读打开状态库，输出包含用户问答和 open_id，应按敏感数据保护，不要提交或公开。反馈按钮只在 Done 后出现，每人每回复只能一票；点击不重写整张卡片，只按元素更新两个按钮文字。

固定操作和只读 context 端点会携带请求上下文：发送者 open_id、事件中的显示名、chat／thread／消息 ID 和当前 senders／messageIds。这些信息会进入固定操作子进程环境和 `action_runs`（`requester`、`request_context`），保留期沿用 `action_runs` 的 90 天；`action_started` 审计只含 open_id 和消息 ID，不含显示名。非只读操作审批通过后另写入 `FEISHU_ACTION_REQUEST_ID`／`APPROVER_OPEN_ID`／`APPROVED_AT`，污染轮次还写入 `TAINT_CONFIRMER_OPEN_ID`；`action_runs.request`／`approver`／`taint_request` 保存对应审批标识。`approval: "none"` 不写这些审批标识，也不设置审批人环境变量；`approval: "open"` 同样不写审批标识、不设置审批人环境变量。`action_runs.approval` 分别记为 `none`／`open`，`action_started` 对污染轮次记 `tainted=true`。这些信息只用于审计和下游记录，不是授权；是否允许执行仍由网关在审批时检查，下游不能据此扩大权限。每个原生进程的 loopback 中继使用独立 token，始终启动（即使没有配置 `actions`），只返回该 worker 所在 slot 的上下文，action 调用仍按原策略审批或拒绝；同账户代码仍可读取环境变量并调用该端点，不是额外隔离边界。

自批判断只使用请求上下文中的 open_id 与配置的 owners：同一个人使用两个账号或另一种身份无法被识别，不能把该规则当作强身份隔离。`forbidSelfApproval` 开启且请求上下文为空时，只允许 owner 批准；拒绝不受自批限制，但点击者仍必须是审批人。自批或未知发起人被拒绝时写入 `approval_self_rejected` 审计，`reason` 为 `self` 或 `unknown_requester`，不写显示名。`actions[].approvers` 和 `projects[].owners` 是静态配置，网关不实时验证群成员关系；approvers 不是该群授权作者时不能点击群内审批卡。`approval: "none"` 不使用 approvers 或自批规则，只要求本轮 senders 全为项目 maintainers；`approval: "open"` 也不使用 approvers 或自批规则，只要求 active senders 非空。`requests` 表随审批记录保存 `requester` 和请求上下文 JSON，应按部署的数据保留策略保护。

内置 daemon 使用 `<work-dir>/service.env` 保存必需凭据和白名单运行变量，写入时尽量使用 0600；Windows 上实际保护取决于用户 profile 的 ACL。`~/.feishu-bot/daemon.json` 只保存绝对路径、平台和安装信息；任务／unit 参数只引用 env 文件路径，不写密钥。升级失败时保留的私有恢复副本同样含凭据，应按原安装数据的权限保管并在处理后删除。不要把 `service.env` 提交到仓库或附在问题报告中。`daemon install` 复制的二进制、配置和 env 文件位于同一账户可读范围，不是额外的安全边界。

话题转递的 CC 原生收件箱 endpoint（socket 与 token）保存在 `dataDir/endpoints/<native>.json`，文件 0600、目录 0700（Windows 上实际保护取决于用户 profile 的 ACL）；它不进入 SQLite、日志或审计，只在登记的 holder PID 与启动时间仍匹配且话题仍选择该会话时于网关重启后恢复，holder 释放、`/new` 或恢复后首次转递失败时删除。该文件与 `service.env` 一样应按本机凭据保护，不要提交或公开。

默认隔离配置不主动继承个人全局登录态。显式 `nativeConfig: inherit` 使用服务账户的原生配置及登录态，原生历史也可能出现在共享配置目录中；其备份、权限和保留周期需单独管理。资料或源码复制跳过常见凭据文件及符号链接，但不是完整的数据防泄漏检查；直接使用 `cwd` 不经过复制过滤。提供资料的人应先确认其可被对应会话使用。

Codex 和 agy 使用自己的原生文件工具。原有针对 Claude 工具的文件范围 hooks 不会在这两个 CLI 中运行。网关按聊天检查飞书历史和附件请求，但原生 shell 及文件工具能够读取哪些本地文件取决于系统账户、原生沙箱和目录权限；独立的房间 HOME 只分开原生配置资料。配置禁止把启用了 Codex 或 agy 的项目绑定到 `allowAllMembers: true` 的群。共享该服务账户的维护者和显式成员须彼此信任，需要相互保密的聊天或项目应分别使用独立的系统账户、网关实例及状态目录。

卡片只展示模型服务实际返回的可展示思考与答案，不展示签名、加密或 redacted thinking。工具轨迹默认不显示，但审批和追问仍可见。群里所有可查看机器人回复的人都能看到卡片；使用者应按群的可见范围决定输入内容。

文件交付仅接受当前项目目录或当前会话（话题范围下为当前话题）的入站附件目录，并在规范路径检查后保存独立交付快照；其他聊天或话题、任意外部路径和符号链接逃逸均被拒绝。

日志有基础脱敏处理，仍不应把完整请求、消息或错误转储当作可公开资料。原生 transcript、附件、配置、状态库、回复卡片快照和备份需按部署要求保护并设定保留周期。

CI 中的测试 CA 只在一次性 GitHub-hosted runner 上显式启用，开发机和 self-hosted runner 拒绝写入系统信任；生产路径保持系统 TLS 验证。详见[实际构建产物回归](docs/validation.md#实际构建产物回归)。

## 故障与披露

`/stop` 保留会话上下文，但无法撤销已发送消息或已发生的外部操作。结果未知的输入与写操作不自动重放；已知卡片可更新重试，创建结果不明确时需人工确认补发。完成表情不代表后台业务已结束或外部服务的独立状态已经验证。

异常退出后先核对本实例的进程，再处理残留锁；不要按进程名批量结束其他 CC，也不要用强杀或重命名锁代替 `daemon stop`。stale lock 只在确认记录的 PID 及派生进程已退出后显式清理，步骤见[运行诊断](docs/runtime-diagnostics.md#服务状态与日志)。Linux 服务可用 systemd control group 管理派生进程；Windows 常驻任务以当前登录用户运行。服务命令不接管其他工具的同名任务／unit，除非显式 `--replace`。

自动化测试不是安全认证，平台身份回调、资源权限与实际模型行为仍需[真实验收](docs/validation.md#飞书与模型真实验收)。报告问题时使用最小化、脱敏的复现材料；不要在公开 issue 或日志附件中发布密钥、对话记录和内部资源标识。

源码删除与历史清除是不同操作。涉及公开发布时，另查[公开发布检查](docs/publication.md)。
