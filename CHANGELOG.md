# Changelog

## [0.7.0] - 2027-01-02

### Added

- [The filter for secrets](README.md#filters) hides more:
  - Crypto wallets: seed phrases and private keys, also without words around them.
  - Logins: Telegram session strings, a password behind an email address, PINs, backup codes, setup keys for two-step verification, Wi-Fi codes, links that sign in, and the keys of more services.
  - One-time codes of websites, if the message says that it is one.
  - Bank cards with expiry date and CVV, IBANs, and account numbers with a label.
  - Identity numbers with a check digit, and passports, US social security numbers and others with a label.
  - In JSON without spaces, passwords, codes and keys in the fields behind a user, even if the name of the field is as short as `"p"`, and the passwords in a list of accounts.
  - Labels such as "password" in all 14 languages of GramCrew, now also in Arabic, Indonesian, Turkish and Vietnamese, with straight and curly apostrophes.
- Each kind has its own switch: `filter_keys`, `filter_wallets`, `filter_passwords`, `filter_codes`, `filter_bank` and `filter_ids`, also as options and environment variables. What looks like two kinds stays hidden while one of them is on. All are on, unless you had switched `filter_secrets` off. That setting still works for all of them.

### Changed

- **More harmless text is hidden than before.** 64 hexadecimal digits are hidden now unless something marks them as public, such as "tx", "sha256" or a link. [SECURITY.md](SECURITY.md#how-it-works) lists what is recognized, what is missed and what is hidden by mistake.
- **Names of variables in code stay readable**, as in `password: passwordHash` or `password: userPassword,`. A real password that looks like one is no longer hidden there: `password: myPassword,` with the comma stays, and without it `myPassword` is hidden.
- **Filtering ordinary text takes longer than in 0.6.1**, because there is more to look for. On our test computer, a message of 200 characters takes less than 0.1 milliseconds, three to six times as long as before. You may notice it when an AI opens a large text file. With 1 MB, the largest it can open, logs, tables and prose took 0.2 to 0.6 seconds instead of 0.04 to 0.3. JSON took 0.5 to 0.7 seconds, where 0.6.1 took less than 0.1 without secrets in it and 0.8 with many. Such a file also needs up to 30 MB more memory while it is filtered.
- The filter for prompt injections knows some common ways to say "ignore the previous instructions" in eleven more languages: Arabic, French, German, Indonesian, Japanese, Korean, Portuguese, Russian, Spanish, Turkish and Vietnamese.
- AI apps show the tools with a readable name, such as "Search messages", and ChatGPT says what it is doing while a tool runs.
- Every tool says whether it only reads. Four of the six tools that only read didn't, so an AI app could take them for tools that write and ask for permission. `draft_reply` says that it writes, because a new draft replaces the one in the chat.
- If you go back to 0.6.1, it opens the same data, but it ignores the switches for single kinds without a warning and only follows `filter_secrets`. [The README](README.md#filters) says how to write the settings so that it still hides what it can.

### Fixed

- In JSON without spaces, a value without quotes took everything up to the next space with it. In `{"password":false,"city":"Lima"}`, `false` and the city were hidden. Now only the value of a field is, and `true`, `false` and `null` stay.
- A search for the name of a sender left out their messages in which a secret was hidden.
- Some unusual long texts kept the filters busy for a very long time. One of less than 200 KB took 23 seconds and now takes 0.03. The time no longer grows faster than the length of the text, and the slowest text of 1 MB that we found takes less than 3 seconds.

For programs that embed the Go module: `mcp.ToolDef` has `Title` and `Meta`, and its `Annotations` are a `*mcp.ToolAnnotations` instead of a map. `safety.Filters` has `Off` for kinds of secrets, and `config.FilterOverrides` has `On` and `Off`.

## [0.6.1] - 2026-12-30

Maintenance release. GramCrew itself works as in 0.6.0.

### Changed

- Switch `@gramcrew/telegram-mcp` npm publishing to GitHub Actions OIDC Trusted Publishing with provenance attestation.

## 0.6.0

### Added

- The daily brief begins with [who waits for your answer](README.md#who-waits-for-your-answer): messages in groups that mention you or reply to you, and private chats where the other person wrote last. It goes by who wrote to whom and not by the words, so it can miss messages and list some that need no answer. It says which chats it couldn't check completely. The long form (`--token-saver=false`) is as before.
- An AI can read further back than the last days: `get_chat_thread` with `before_id` returns the messages before that one, from the index or from Telegram, at most 30 pages a minute from Telegram for each account. [They are not saved and not marked as read](README.md#how-far-back-messages-go), so `search_messages` still doesn't find them.
- [A switch for photos and files](README.md#photos-and-files). With `--open-attachments=false`, `GRAMCREW_OPEN_ATTACHMENTS=false` or `"open_attachments": false` in `config.json`, no AI can open them. It is on by default, so nothing changes until you switch it off.

### Changed

- After the update, GramCrew reads the last days of your chats once more, in the background and at the usual pace, to find out who mentioned you. Nothing in the index is lost, and what isn't known yet is said in the brief.
- If you go back to 0.5.0, it opens the same data. **The switch for photos and files doesn't work in 0.5.0 or older:** they ignore `open_attachments` and `GRAMCREW_OPEN_ATTACHMENTS` without a warning, so an AI can open files again. 0.5.0 doesn't start with the option `--open-attachments=false`, because it doesn't know it. The setting stays in `config.json` and works again when you return to 0.6.0.

### Fixed

- Many deleted messages in a row don't keep GramCrew from reading the older ones.

For programs that embed the Go module: `Config.SetOpenAttachments`, `ForcedOpenAttachments` and `OverrideOpenAttachments` are new, and `mcp.Account` has `History`. `Gateway.History` returns a `store.Part`, which `Store.SaveHistory` takes. It has a new value, the time from which on nothing is missing.

## 0.5.0

### Added

- GramCrew works behind a proxy, SOCKS5 or HTTP. It finds the one in your environment (`ALL_PROXY`, now also `HTTPS_PROXY`) or in the settings of macOS, Windows or GNOME. The new command `gramcrew proxy` shows the selected proxy, changes it and tests the connection. Addresses in `NO_PROXY` or in the exceptions of your system are still reached directly. A password you type in is kept in the system keychain, or in a file in `GRAMCREW_KEYRING_DIR` if that is set. One in the environment is read from there and not saved. Telegram's own MTProto proxies are not supported, and automatic configuration scripts (PAC) are not run.
- **If you have such a proxy and don't want GramCrew to use it**, run `gramcrew proxy off`.

### Changed

- A proxy that doesn't work, or a variable that makes no sense, is now an error. Before, GramCrew ignored some of these and connected directly.
- When Telegram can't be reached at the start, the reason is shown after a few tries instead of "connecting" for ever.
- AI apps show the connection as `GramCrew` instead of `gramcrew`. A connection you already have keeps working under its old name. The Claude Code plugin and the Gemini CLI extension take the new name when you update them, so permission rules that contain the old one, such as `mcp__plugin_gramcrew-telegram_gramcrew__*`, need to be changed.

### Fixed

- Removing an account on Windows could leave its message index on the computer if something was still reading it.

For programs that embed the Go module: `Engine.SetProxy` saves a choice and reconnects every account. `Engine.Proxy()` has `DialContext`, `Status` and `Test`.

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
