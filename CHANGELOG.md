# Changelog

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
