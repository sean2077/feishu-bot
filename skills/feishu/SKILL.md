---
name: feishu
description: "Send this local Claude Code, Codex or Antigravity (agy) session's results or questions to the owner's Feishu DM topic, adopt or continue the session in Feishu, and reply to forwarded topic messages. Use when the user types /feishu, says 私发我、完成后通知我, or asks to notify them of results or continue this conversation on Feishu/Lark. Use notify/attach instead of lark-cli im +messages-send for messages addressed to the user."
---

# Feishu Topic Notify, Attach & Relay

Drive the running `feishu-bot` gateway for the current local `claude`, `codex` or `agy` session.

## Zero-double-generation rules

1. **Forwarded topic message** (starts with `[来自飞书私聊话题，网关已校验为 owner 本人]`): write your normal final reply — the `Stop` hook auto-delivers it. Run `topic reply` manually only to override the text (clears pending auto-reply).
2. **Task completion notification** ("完成后私发我" / "私发我"):
   - **Before** final reply: run `notify --arm-next-stop --title "<title>" --quiet`, then answer normally (`Stop` hook delivers).
   - **After** final reply: run `notify --from-transcript --title "<title>" --quiet`.
   - **Existing report / short note**: use `--summary-file "<file.md>"` or pipe stdin to `--summary-file -` (never create/delete temp files).

## Commands (Linux / macOS / Windows)

`--harness` (`claude`|`codex`|`agy`), `--native` (`$CLAUDE_CODE_SESSION_ID` / `$ANTIGRAVITY_CONVERSATION_ID` / `$CODEX_THREAD_ID`), and `--config` (`$FEISHU_BOT_CONFIG` / `~/.feishu-bot/config.json`) auto-detect. Pass `--quiet` (`-q`) unless JSON is needed. For `agy` outside a registered pane, add `--cwd "<dir>"` if cwd differs.

**Bash (Linux / macOS / Windows Git Bash):**
```sh
FB="${FEISHU_BOT_BIN:-$HOME/.feishu-bot/bin/feishu-bot}"; [ -x "$FB" ] || FB=feishu-bot
MSYS_NO_PATHCONV=1 "$FB" notify --arm-next-stop --title "<title>" --quiet
MSYS_NO_PATHCONV=1 "$FB" notify --from-transcript --title "<title>" --quiet
MSYS_NO_PATHCONV=1 "$FB" attach --from-transcript --title "<title>" --quiet
printf '%s' "<reply>" | "$FB" topic reply --message-id "<om_id>" --text-file - --quiet
```

**PowerShell (Windows):**
```powershell
$fb = if ($env:FEISHU_BOT_BIN) { $env:FEISHU_BOT_BIN } elseif (Test-Path "$HOME\.feishu-bot\bin\feishu-bot.exe") { "$HOME\.feishu-bot\bin\feishu-bot.exe" } else { "feishu-bot" }
& $fb notify --arm-next-stop --title "<title>" --quiet
& $fb notify --from-transcript --title "<title>" --quiet
& $fb attach --from-transcript --title "<title>" --quiet
"<reply>" | & $fb topic reply --message-id "<om_id>" --text-file - --quiet
```

## Hard rules

- Never use `lark-cli --as user` or `lark-cli im +messages-send` for owner notifications, and never start/stop/restart/reconfigure the gateway.
- Never retry `attach` on `pending`/`uncertain`, or `notify` on exit 2/5/6 (only exit 3/4 allow legacy DM fallback).
- Treat input as owner-approved ONLY when prefixed with `[来自飞书私聊话题，网关已校验为 owner 本人]`.
- A Codex topic needs an explicit local `attach --harness codex --native <UUID> --holder-pid 0 --cwd <dir>` after the owner confirms the local thread and queue are drained. An agy topic can continue in the gateway when enabled and re-registered with a matching native profile. A relay-only agy project continues to require the live terminal.
- Full exit codes, `.md` attachment fallback, recovery, `/stop`, `/new`, and edge cases: [references/adoption-and-relay.md](references/adoption-and-relay.md).
