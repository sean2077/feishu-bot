# Adoption, Notify & Relay Reference

Detailed lifecycle, exit codes, recovery semantics, and edge cases for the `feishu` skill driving `feishu-bot`.

## Prerequisites

- The `feishu-bot` gateway must already be running; `attach` and `notify` never start it.
- The target DM must configure `dms[].adoptRoots`, and its bound project must use `nativeConfig: "inherit"`.
- If multiple DMs enable `adoptRoots`, pass `--user <open_id>`. Never guess a user ID.
- `--config` defaults to `$FEISHU_BOT_CONFIG`, then `~/.feishu-bot/config.json`.
- `--harness` auto-detects from `$CLAUDE_CODE_SESSION_ID` (`claude`) or `$ANTIGRAVITY_CONVERSATION_ID` (`agy`), or `$CODEX_THREAD_ID` (`codex`). Pass `--harness claude|agy|codex` explicitly only when overriding.

## Harness Behavior Matrix

| Backend | Live owner messages | Automatic reply | Gateway takeover |
|---|---|---|---|
| Claude Code | Native CC inbox with a registered socket and token | `hook claude prompt` and `stop` | After terminal release, with its saved ID and inherited profile |
| agy | `agy agentapi send-message` to the registered local language server | `hook agy pre-invocation` and `stop` | When enabled for the project and registered by a matching native profile. Earlier registrations and relay-only projects keep live forwarding |
| Codex | `codex queue --thread <UUID> --message <text>` | `hook codex prompt` and `stop`, matched to the same thread and turn ID | Only after the local owner verifies the queue is drained, exits, and explicitly runs `attach --harness codex --native <UUID> --holder-pid 0 --cwd <dir>` |

The gateway validates the physical working directory against the owner's adoption roots. Use the Codex Stop hook or explicit text when a paginated thread has no JSONL transcript. Codex hook installation is documented in [deployment](../../../docs/deployment.md#codex-和-agy-的终端接力).

## Zero-Double-Generation Mechanics

### 1. Forwarded Topic Messages (Stop-Hook Auto-Delivery)

- When a forwarded Feishu message arrives with `[来自飞书私聊话题，网关已校验为 owner 本人]` and `消息ID: <om_id>`, the `prompt` (Claude) or `pre-invocation` (agy) hook writes `<dataDir>/relay-pending/<native>.reply.json` (`0600`).
- Any normal local terminal prompt removes stale `.reply.json` so local conversations never reply to Feishu.
- When the turn finishes cleanly (`Stop` hook; for `agy`, only on `terminationReason == "NO_TOOL_CALL"` or empty reason without error while idle and not continuing), the hook claims `.reply.json`, reads the final assistant text (preferring `transcript_full.jsonl` for `agy`), and spawns a detached `feishu-bot topic reply --delete-text-file --quiet` worker.
- Running `feishu-bot topic reply --message-id <om_id> ...` manually clears the matching `.reply.json` upon success so the Stop hook does not duplicate it.
- Pending state files expire automatically after 2 hours.

### 2. Task Notifications (`notify`)

- **`--arm-next-stop`**: writes `<dataDir>/relay-pending/<native>.notify.json` (`0600`) and exits 0 immediately (`armed native=<short>` with `--quiet`). When the turn finishes, the Stop hook delivers the final assistant answer via detached `feishu-bot notify`.
- **`--from-transcript`**: reads the latest assistant answer directly from the local transcript (skipping thinking/redacted_thinking/tool blocks for Claude, and preferring `transcript_full.jsonl` `MODEL` `*_RESPONSE` entries for `agy`).
- **Existing report / stdin**: pass `--summary-file <path>` for an existing report, or pipe short text to `--summary-file -`.
- **Long-text attachment fallback**: when a `notify` summary or `topic reply` exceeds the message character limit, the gateway sends a truncated preview noting `完整正文见附件` and uploads the full original markdown as a `.md` attachment into the topic. If file upload fails, the preview still succeeds and `warnings` reports the upload failure.

## Exit Codes & Result Semantics

### `notify` exit codes

- `0`: Delivered (`ok: true`, or armed for `--arm-next-stop`).
- `2`: `pending` or `uncertain` — report the state and root message ID; **never resend**.
- `3`: `not_configured` — DM/project adoption not configured; safe for legacy DM fallback if the user expects one.
- `4`: `gateway_unavailable` — gateway not running; safe for legacy DM fallback.
- `5`: `invalid_request` — fix parameters/path/ownership; do not resend blindly.
- `6`: `transport_failure` or timeout — delivery may be unconfirmed; check Feishu and **do not resend blindly**.

### `attach` result states

- `ok: true`, `state: "open"`: topic is bound. For Claude Code, tell the user `/exit` lets the topic take over; for agy and Codex, use the takeover conditions above.
- `ok: false`, `state: "pending"`: still processing; check DM shortly, do not retry.
- `ok: false`, `state: "uncertain"`: external write unconfirmed; inspect DM root message, never retry automatically.
- 30-second timeout: result unconfirmed (request withdrawn only if not yet picked up); check Feishu before taking action.

### `topic reply` rules

- Each forwarded message can be replied to **once**; a duplicate returns `invalid_request` (`该消息已回复`). Use `notify` to post later progress updates.
- Answer each forwarded message separately; never merge multiple wrappers into one reply.
- If a reply reports `truncated: true`, note that the preview was shortened and full text was attached as a `.md` file (unless `warnings` reports upload failure).
- If the gateway reports `转递结果未确认`, do not resend automatically; inspect the terminal or ask the user to re-send.

## Lifecycle, Discovery & Recovery

- **Display identity**: the root card shows the working directory, native ID and harness-specific takeover information. Topic replies identify the bound session.
- **Lookup**: `feishu-bot topics [--native ID] [--all] [--json]` lists adopted topics (`name`, `native`, `harness`, `thread`, `root`, `state`, `holder_alive`, `last_active`, `topic_url`). Archived topics are hidden unless `--all` is passed and restore in place on owner message, `notify`, or `attach`.
- **Restart & rediscovery**: persisted endpoints live in `dataDir/endpoints/<native>.json` (`0600`) and stay out of SQLite, logs, and audit. On gateway restart, endpoints restore while the same holder PID and start time remain alive. When a stored Claude holder is missing/dead, the gateway scans `$CLAUDE_CONFIG_DIR/sessions` (`entrypoint: cli` only) and falls back to Pane Registry v1 (`agent-panes`) on Windows/macOS/Linux to recover credentials (cached 30 seconds).
- **Busy room protection**: if the gateway is actively running a turn, `notify` still appends the message but warns that local holder/endpoint registration was skipped; run `/stop` in the topic before taking over locally. Confirmed idle warm workers are retired automatically.
- **`/stop` and `/new`**: while the local terminal holds the session, `/stop` cancels only gateway-side queued inputs, approvals, and receipts — stop running tasks inside the local terminal. `/new` opens a fresh gateway session in the same topic and releases the previous holder/relay binding.
- **Avoiding two writers (Claude Code)**: before running `claude --resume` locally on an adopted topic the gateway already took over, send `/stop` in the topic first.
