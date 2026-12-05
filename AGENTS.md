# feishu-bot

- Feishu + native Claude Code, Codex app-server and Antigravity ACP. Preserve native streaming input, compaction and background work; do not add a second planner or business scheduler. Administrator-configured read-only `projects[].preContext` only injects sourced context; it does not plan steps, replace native tools, or gate input.
- Linux, macOS and Windows use the same native service; built-in daemon management is Linux/Windows only. Start sessions on demand and reuse warm processes; reclaim only confirmed idle processes without discarding history.
- Group triggers require an allowed chat, allowed author and explicit bot mention. A single `groups[]` binding with `chatId: "*"` covers otherwise unlisted groups; explicit bindings win. `members` adds authors, `allowAllMembers` admits any user in that chat, and project maintainers are always allowed. A group may opt out of only the mention requirement with `groups[].mentionOptional`; chat and author authorization still apply. A group with `allowOtherBots` may also admit other bots; their content is untrusted, only an explicit @ triggers and each bot/topic is capped at two consecutive turns. `mention_bot` is a maintainer-only, allowlist-only one-shot outgoing mention and never grants actions or approvals. DMs require an allowed user. Reject silently before context, downloads or reactions.
- Background pre-injection defaults to zero. History, quotes, pagination and attachments must enforce current chat and author scope. Only a DM explicitly configuring `dms[].historyChats` may read another group; the request must come from the DM user, that user must be a target-group maintainer or explicit member (allowAllMembers does not count), reads are text-only and audited, and a DM is never a readable target. A group never reads another group. Never turn history access into a general cross-chat tool.
- Preserve the native session across process reclamation, restart, stop and compact. Only explicit new-session operations rotate it. Never silently replace a failed resume.
- One group session per chat by default; `groups[].sessionScope: "thread"` gives each Feishu topic its own room and session (a new top-level trigger opens a topic). Topics share the chat workspace by default; explicit `threadWorkspaces` bindings select existing directories while preserving room keys, native HOME and launch-identity checks. Decide topic membership by `thread_id`, never `root_id` alone, and never fall back from a topic to the chat session.
- A local Claude Code session may be adopted into a DM as a Feishu topic only through an explicit local `attach` request, only when `dms[].adoptRoots` is configured and the bound project inherits the live Claude configuration. The transcript supplies the working directory, which is revalidated against the roots; a live terminal holder queues input without starting a native process. After the holder exits, the adopted session resumes on the same native ID with the terminal's own Claude Code configuration — the same model, parameters and credential the local session used, read through the inherited user configuration; the gateway does not inject its model environment in that case. An explicit session `/model` profile switches it to the gateway model, and `/new` keeps the project model. When the stored holder is missing or dead, the gateway re-discovers a live interactive CLI process for that native session from the local Claude Code session registry and restores forwarding; the scan runs only in that state and its outcome is cached for 30 seconds, so ordinary messages never scan. Only an open record with an exact `thread_id` and root message ID is routable; a shape-valid key without that record is rejected. Pending or uncertain adoptions report status, never replay the external write, and keep the root message as evidence.
- A gateway-verified owner DM topic message forwarded through the live Claude Code native inbox is the owner's own input and may approve gated operations; it carries a verified-owner wrapper, only the DM owner's messages are forwarded, attachments are best-effort, and unanswered forwards are marked uncertain and never replayed. The native inbox protocol is experimental, its socket/token stay out of SQLite, logs and audit, a restart copy is limited to a per-native 0600 file under `dataDir/endpoints`, and Codex uses its own queue protocol.
- Distribution-only skills live at top-level `skills/`; the Feishu adoption/notify skill is installed globally from `skills/feishu` and is deliberately not projected into `.agents/skills` or `.claude/skills`.
- Compact is a native command at a turn boundary, not a summarization prompt. No gateway automatic compaction. Preserve approvals while a control command is waiting.
- Keep reasoning and answers in one reply card, omit tool traces, bind input origins, and mark Done only after successful final delivery. Signatures and redacted thinking are not display content.
- Preserve ownership on sessions, callbacks, attachments and outputs. Do not replay uncertain external writes or evict active background work and approvals.
- Use native permission rules and scoped maintainer approvals. `actions[].approval` may be `"card"`, `"none"`, or `"open"`: `"none"` is an administrator-opted direct path only when every sender of the turn's active deliveries is a project maintainer; `"open"` requires any non-empty active senders and delegates authorization to the action itself. Both direct modes reject turns containing a bot sender; `"card"` approvals still require a human click. Both direct modes stay direct on tainted turns and record `tainted=true`. Same-account directories are not a security sandbox.
- Keep documentation, examples, prompts, PR descriptions and comments independent of any individual's environment or private discussions. Use fictional identifiers and reserved example domains; never copy deployment credentials, internal endpoints or personal paths.
- Document existing capabilities and limitations. Support different usage scenarios through configuration, not a general-purpose platform framework.
- The production service is Go. Keep each managed CLI as a direct child; do not reintroduce per-session Node workers or a second agent loop. Preserve durable session and conversation identity during migrations. Schema 6 binds each session to its harness; restore with that harness only.
- Run relevant tests, `go test -race ./...`, `go vet ./...` and the native CLI fixtures when available. Separate simulated-provider evidence, platform CI and live-service acceptance; report only what actually ran.

## 开始工作

以下命令默认在仓库根目录执行。仓库没有 Makefile、Justfile 或 Taskfile；构建和检查直接使用 Go 命令。

- 构建：`go build -trimpath -o ./bin/feishu-bot ./cmd/feishu-bot`；Windows 输出 `./bin/feishu-bot.exe`。生产构建使用 `CGO_ENABLED=0`；注入 `git describe` 版本的本地构建见[从源码构建](docs/deployment.md#从源码构建)。
- 检查：`go test -race ./...`、`go vet ./...`。竞态检测需要平台的 C 工具链；CI 保留 Ubuntu／Windows 的 Go 1.25／1.27，并覆盖 Linux arm64 与 macOS 两种架构。
- 原生协议回归：设置 `CLAUDE_NATIVE_PATH` 指向 Claude Code 2.1.321 后运行 `go test -race -count=1 -timeout 180s ./internal/native ./internal/integration ./cmd/benchmark-native`；未设置时相关用例明确跳过。
- 使用与部署命令：`./bin/feishu-bot init|doctor|run|daemon ...`；完整路径、配置和限制见[部署与配置](docs/deployment.md)。

## 文档、规格与术语

- 文档索引、所有权和历史状态见[docs/README.md](docs/README.md)；新文档按该页的放置规则归属。
- [架构](docs/architecture.md)和[对话行为](docs/conversation-contract.md)是当前行为契约；`docs/iteration-status*.md` 是 TypeScript 迁移前的历史证据，不是当前实现。
- 代码、配置、SQLite schema 和测试是已实现行为的最终证据；文档中的“已修复”“已验证”仍须按[验证与验收](docs/validation.md)区分模拟测试、平台 CI 和真实飞书／模型验收。
- 项目术语统一定义在[术语](docs/terminology.md)；新增持久概念时更新该页，不在多处重复定义。

## 交付与发布

- 现有历史混用 `feat:`、`fix:`、`test:`、`docs:`、`refactor:` 等前缀和句子式标题；仓库没有提交信息检查钩子。发布分析工具按前缀推断版本，未分类提交需人工确认。
- 完成边界按请求区分：本地提交、推送、PR、合并和发布互不授权。CI 在 push `main` 和 PR 上运行；只报告实际运行的结果。
- [CHANGELOG](CHANGELOG.md)是版本记录权威；推送严格稳定标签 `vMAJOR.MINOR.PATCH` 触发五个平台的构建、验证和 GitHub Release 发布。版本映射、产物、失败重跑与完成边界见[版本发布](docs/releasing.md)。公开与可见性按[公开发布检查](docs/publication.md)由维护者确认。

## 环境与协作

- 需要 Go 1.25+ 和 Git；真实原生协议测试还需要 Claude Code 2.1.321。生产二进制不依赖 Node.js、npm 或 CGO 动态库。
- Windows 使用 Git for Windows；Linux、macOS 和 Windows 共用同一原生服务。macOS 使用前台 `run` 或外部服务管理，内置 `daemon` 暂不支持 macOS。
- Agent harness 位于 `.agents/`，`.claude/` 和 `.codex/` 是投影。Hooks 需要 Python 3.8+ 和真实符号链接；Windows 需启用 Git `core.symlinks`，否则 `agent-scaffold verify` 会失败。

<!-- agent-scaffold:start (managed; edit outside) profile=default domains=docs,tools,testing,specs,terminology,git,release,environment -->
## Agent Harness

`.agents/` is the harness source; `.claude/` and `.codex/` hold generated projections. `CLAUDE.md` links to this contract.

### Session and task context

Honor the user's session entry; prefer task-local implementation/review. Resolve the task checkout and revision; use its `AGENTS.md` chain, terminology, skills, and tool working directories. Pass peers its absolute path and review revision. A shell `cd` does not reload host instructions or permissions; resolve access or guidance conflicts explicitly.

### Worktree-per-change (hard rule)

Never edit the primary worktree, including docs. Reuse an assigned linked worktree; otherwise, if the scaffold owns creation, run `bash .agents/tools/worktree.sh new <name>`.

Keep one lifecycle owner. `done --dir <absolute-wt>` merges, ff-only pushes, and removes the worktree; it requires explicit authorization and scaffold ownership, runs outside that worktree, and is not a PR/MR handoff. Leave externally managed worktrees to their owner instead of merging or cleaning them up. Bypass the trunk guard only with explicit user approval. For a branch already merged through a PR, follow the cleanup order in [CONTRIBUTING](CONTRIBUTING.md#pr-合并后的-worktree-收尾); never run a pushing `done` on it.

### Authority documents (hard rules)

`AGENTS.md` is the canonical repository-level Agent contract; read the applicable nested chain before acting. Keep it lean and current; route detail to project docs and nest only for real local differences. Repair durable guidance drift in the same change; follow higher-priority instructions and surface material disagreement instead of guessing. Interpret document status and freshness alongside repository evidence and user intent.

### Project terminology (hard rule)

Every Agent, project skill, and subagent uses the declared glossary, else root `CONTEXT-MAP.md`, then `CONTEXT.md`; read only relevant contexts before using project terms. A term and each language equivalent are equally valid names for one concept — use whichever is clearest and do not force one language. Reserve avoided names for history or compatibility. Resolve durable term changes with evidence and owner intent; update the glossary in the same change. Adopt an existing glossary; add definitions as durable concepts are resolved.

### Convention guides

Before the matching work, read its generic guide; project documentation and nested contracts win where they are more specific.

- Documentation: `.agents/conventions/docs.md`
- Commands and tools: `.agents/conventions/tools.md`
- Tests: `.agents/conventions/testing.md`
- Specifications and design records: `.agents/conventions/specs.md`
- Glossary changes: `.agents/conventions/terminology.md`
- Commits and delivery: `.agents/conventions/git.md`
- Version bumps, tags, and publication: `.agents/tools/release/README.md`
- Setup and shared environments: `.agents/conventions/environment.md`

### Sources and projections

- Edit skills in `.agents/skills/`, then run `bash .agents/relink-skills.sh`; commit source and symlinks.
- Edit subagents in `.agents/subagents/`, then run `python .agents/tools/generate-subagents.py`; commit source and projections.
- Do not hand-edit host projections or scaffold runtime (`.agents/tools/**`, `.agents/conventions/**`, `.agents/relink-skills.sh`, `.agents/symlink-manager.py`); use `agent-scaffold upgrade`, then `agent-scaffold verify`.
- **Third-party skills** follow project-owned placement and installation policy; preserve unrelated entries.

For Codex, confirm project trust, agent discovery, and `/hooks` approval; re-review changed definitions. Restore symlink/hardlink targets with Git, not Claude checkpoints.
<!-- agent-scaffold:end -->
