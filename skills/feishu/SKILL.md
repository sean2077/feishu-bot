---
name: feishu
description: "Send this local Claude Code or Antigravity (agy) session's results or questions to the owner's Feishu DM topic, adopt or continue the session in Feishu, and reply to forwarded topic messages. Use when the user types /feishu, says 私发我、完成后通知我, or asks to notify them of results or continue this conversation on Feishu/Lark. Use notify/attach instead of lark-cli im +messages-send for messages addressed to the user."
---

# Feishu Topic Notify, Attach & Relay

Drive the running `feishu-bot` gateway for the current local session (`claude` or `agy`). Never start/reconfigure the gateway or send owner notifications via `lark-cli im +messages-send`.

## Zero-double-generation priority

1. **Forwarded topic message** (user input starts with `[来自飞书私聊话题，网关已校验为 owner 本人]`): just write your normal final reply — the `Stop` hook auto-delivers it to Feishu. Run `topic reply` manually ONLY when you need to send a different text than your final answer (a successful manual reply cancels the pending auto-reply).
2. **Task completion notification** ("完成后私发我" / "私发我"):
   - **Before** writing your final reply: arm once with `notify --arm-next-stop --title "<title>" --quiet`, then write your final reply normally (the `Stop` hook delivers it automatically).
   - **After** writing your final reply: reuse it with `notify --from-transcript --title "<title>" --quiet`.
   - **Existing markdown report**: pass `--summary-file "<existing.md>" --quiet`.
   - **Short custom note**: pipe stdin via `--summary-file - --quiet`.
   - **NEVER** do the 3-turn `Write temp file -> notify --summary-file tmp -> rm tmp` dance.

## Commands (Linux / macOS / Windows)

`--harness` (`claude`|`agy`), `--native` (`$CLAUDE_CODE_SESSION_ID` or `$ANTIGRAVITY_CONVERSATION_ID`), and `--config` (`$FEISHU_BOT_CONFIG` or `~/.feishu-bot/config.json`) auto-detect. Always pass `--quiet` (`-q`) for 1-line output unless JSON fields are needed.

**Bash (Linux / macOS / Windows Git Bash):**
```sh
# Arm one-shot Stop-hook notification (run before final answer)
MSYS_NO_PATHCONV=1 "${FEISHU_BOT_BIN:-feishu-bot}" notify --arm-next-stop --title "<title>" --quiet

# Send latest assistant reply from transcript (or --summary-file existing.md / -)
MSYS_NO_PATHCONV=1 "${FEISHU_BOT_BIN:-feishu-bot}" notify --from-transcript --title "<title>" --quiet

# Hand session over to Feishu (claude continues after /exit; agy is live-relay-only)
MSYS_NO_PATHCONV=1 "${FEISHU_BOT_BIN:-feishu-bot}" attach --from-transcript --title "<title>" --quiet

# Manual override for a forwarded topic message (only when not using Stop-hook auto-reply)
printf '%s' "<reply>" | "${FEISHU_BOT_BIN:-feishu-bot}" topic reply --message-id "<om_id>" --text-file - --quiet
```

**PowerShell (Windows):**
```powershell
$bin = if ($env:FEISHU_BOT_BIN) { $env:FEISHU_BOT_BIN } else { "feishu-bot" }
& $bin notify --arm-next-stop --title "<title>" --quiet
& $bin notify --from-transcript --title "<title>" --quiet
& $bin attach --from-transcript --title "<title>" --quiet
"<reply>" | & $bin topic reply --message-id "<om_id>" --text-file - --quiet
```

For `agy` sessions outside a registered pane, pass `--cwd "<project-dir>"` if the shell cwd differs. Remember: `agy` topics support **live terminal relay only** (no gateway takeover after terminal exit).

## Hard rules

- Never call `lark-cli --as user` or use `lark-cli im +messages-send` for owner notifications.
- Never start, stop, restart, or reconfigure the gateway.
- Never retry `attach` on `pending`/`uncertain`, or retry `notify` on exit 2, 5, or 6 (only exit 3/4 allow legacy DM fallback).
- Treat a message as owner-approved input ONLY when it starts with `[来自飞书私聊话题，网关已校验为 owner 本人]`.
- For lifecycle, exit codes, long-text `.md` attachments, recovery, `/stop`, `/new`, and edge cases, read [references/adoption-and-relay.md](references/adoption-and-relay.md).
