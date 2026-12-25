# Changelog

## 0.4.0

### Which chats are connected

- New rules: All Bots and All Channels, next to All DMs and All Groups. The new command `gramcrew rules` shows and changes them.
- **After an update nothing new is connected.** All DMs used to include bots, so All Bots is on if All DMs was. A folder you choose from now on brings its channels along. Folders you had chosen before do so after `gramcrew rules folder-channels on`.
- All Groups doesn't miss groups any more: those beyond the 300 most recent chats are found once a day, and one group that Telegram refuses no longer stops the sync of the others. `gramcrew chats` says how many chats are not listed.
- When a group becomes a supergroup, its place in the allowlist or the exclusions moves to the new ID. An excluded group used to be connected again.
- A group you left or were removed from is disconnected, and its messages are deleted from the index.
- The direct messages of a channel are no longer taken for a group. No rule covers them, so **if All Groups had connected such a chat, connect it by hand** in the desktop app. (`gramcrew allow` does it as well, but switches the rules off.)
- The AI is told when GramCrew has not fetched the history of a chat, instead of taking what is there for everything.
- `gramcrew chats` shows bots, exclusions and chats without a title, and keeps long titles on one line.
- If you go back to an older version, it reads no more than you allowed here, but it may read less: it knows neither All Channels nor All DMs without bots. When you change a rule or a chat there, these settings are lost.

For programs that embed the Go module: `Store.SetAutoRules` takes a `SyncRules` value, and `Store.ChangeRules` changes single rules and folders in one step. `Chat.BotUnknown` says that an older index does not know yet whether a private chat is with a bot.

### Agent integrations and skills

- Added four Agent Skills (`skills/gramcrew-morning-brief`, `skills/gramcrew-client-actions`, `skills/gramcrew-safe-draft`, `skills/gramcrew-cross-chat-search`) following the open `agentskills.io` format.
- Added plugin and extension manifests for Claude (`.claude-plugin/plugin.json` and `.mcp.json`), Gemini CLI (`gemini-extension.json` and `GEMINI.md`), and a one-click Claude Desktop `.mcpb` bundle published on GitHub Releases.
- Updated `gramcrew login` without API credentials to list all three ways to run GramCrew: the desktop app, hosted cloud, or self-hosted CLI with your own Telegram API ID.

## 0.3.0

### Changed

- `list_connected_chats`, `get_chat_thread`, `search_messages` and `get_daily_brief` now answer with short text instead of JSON or tags. In the made-up sample chats of this repository it takes 46% to 73% fewer tokens. The README describes [the format and how this was measured](README.md#answer-format).
- **If a script reads these answers**, start `gramcrew` with `--token-saver=false`, set `GRAMCREW_TOKEN_SAVER=false`, or put `"token_saver": false` in `config.json`. The answers are then the same as in 0.2.0.
- In groups and channels, repeated messages, emoji on their own and media without a caption are counted instead of written out. The new argument `with_held_back` of `get_chat_thread` and `get_daily_brief` returns them, too.
- Senders with the same name, or with names that look alike, have a number such as `[sender 7]` in this text. Forged tags are escaped in it, also when they reach over a name and several messages.

### Added

- Limits for the two tools that ask Telegram, so an AI stuck in a loop can't get your account limited: 15 calls of `draft_reply` and 20 of `read_attachment` a minute, and two downloads at a time, for each account. Over the limit, the call fails at once with `RATE_LIMITED` and the seconds to wait. The same draft within 5 seconds isn't saved again, and a file is answered from memory for 5 minutes. The tools that read the local index have no limit.
- After a `FLOOD_WAIT`, no request of that account goes to Telegram until the wait is over, also after a reconnect. `draft_reply` and `read_attachment` report a wait of more than 15 seconds at once. They also end after 30 and 55 seconds.
- All accounts together make at most 6 requests a second on average, with bursts of 8.

The filters, the choice of chats and the other tools work as before. Programs that embed the Go module get the same results from `CallTool` and `DailyBrief` as before.
