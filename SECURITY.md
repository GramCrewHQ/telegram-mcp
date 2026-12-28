# Security

## Report a vulnerability

Write to **security@gramcrew.com**. Please don't open a public issue. Include the version (`gramcrew version`), your operating system and the steps to reproduce it. Leave out real session files, tokens and private messages.

We fix security problems in the latest release.

## Where your data goes

`gramcrew` talks to Telegram's servers and to programs on your computer. GramCrew has no server that receives your sessions, messages, contacts or usage data, and this repository contains no telemetry. The AI app you connect does receive the messages and files its tool calls return, and its own privacy terms apply to them.

## How it works

**Sessions.** A random 256-bit master key is stored in the macOS Keychain, Windows Credential Manager or the Linux Secret Service. Each account gets its own AES-256-GCM key, derived from the master key with HKDF-SHA256 and the account ID. A session file copied to another computer, or into another account's folder, can't be decrypted. Removing the last account deletes the master key.

**Proxy.** The password of a proxy you set up with GramCrew is stored in the same keychain, or in a file in `GRAMCREW_KEYRING_DIR` if that is set. A password in `ALL_PROXY` or `HTTPS_PROXY` is read from there and not saved. Neither is written to `config.json` or the debug log. If the proxy fails, GramCrew reports it and doesn't connect without it. Whoever runs the proxy sees that you connect to Telegram, but can't read the traffic. The connection test asks Telegram's server for the first step of a connection and signs nobody in.

**Telegram requests.** A guard checks every API call before it is sent. It allows reads, the calls needed for sign-in and `messages.saveDraft`. It rejects read receipts, view counters, sending, editing, deleting, downloads that nobody asked for and any method it doesn't know. Creating a Telegram account is blocked too.

**Signing in.** You can use a QR code or your phone number. The number, the code and the two-step verification password go to Telegram only. They are kept in memory while you sign in and never written to disk or to the debug log. When you cancel, quit or let five minutes pass, GramCrew asks Telegram to cancel the unused code. Without a connection it can't, and the code expires on its own.

**Accounts.** Each account has its own connection, session, index and allowlist. When a chat ID exists in more than one account, tools that read a thread or save a draft refuse to guess. They return the matching accounts, and the draft goes through the connection of the account that was named.

**Allowlist.** Every query that returns messages requires the chat to be connected. Disconnecting a chat deletes its indexed messages.

**Telegram login codes.** Telegram sends login codes and new-device alerts from its service account (user ID 777000). That chat is blocked in the code and no setting can open it: not the filters below, not a rule such as All DMs or All Bots, not a folder and not `gramcrew allow 777000`. It is left out of every list and unread count, its messages are never stored, and the guard rejects requests for its history and drafts to it. What an older version stored is deleted on the next start. Copies of its messages that you forward to a connected chat are skipped too, but a code that someone types or pastes into a chat is ordinary text.

**Local access.** The MCP endpoint and the daemon API listen on `127.0.0.1` only and require separate 256-bit bearer tokens. The MCP token in `config.json` stays the same so that AI apps keep working. The daemon token in `daemon.json` changes on every start, and only it gives access to the full chat list. Both files have mode `0600`. The CLI rejects a `daemon.json` that points to another machine and, on macOS and Linux, one that belongs to another user or is readable by others. It sends the token only while the lock shows that a GramCrew process is alive.

**Prompt injection.** Tool results mark message text as untrusted data. In the [short form](README.md#answer-format), which is the default, every line of it is indented, and titles and file names come last on their line, so nothing can pass for a sender, another message or a note of GramCrew, and forged tags are escaped. In the long form it is wrapped in tags and escaped so that it can't close its own wrapper. A fixed list of rules in [`core/safety`](core/safety) also checks each message, sender name and chat title for shell commands, attempts to read credentials, prompt injection and forged tags. By default, text that matches is hidden. The AI gets a note in its place, with the sender, the time and the kind of match, and you can read the original in Telegram. With `filter_unsafe_content` off, the text is passed on with a warning that tells the AI to treat it as quoted text. Nothing leaves your computer for this check.

This lowers the risk, but a model can still be fooled. The rules look for known patterns, so new wording, encoded text or an attack split over several messages can pass unnoticed. They also hide some harmless messages, for example between developers who discuss shell commands. The limits above hold even then: it can't send, and it can't read chats you didn't connect. GramCrew has no control over other tools in the same AI app. If yours can run commands or read files, keep its approval prompts on.

**Secrets in messages.** Before a tool returns text, private keys, API keys and tokens with a known format, logins in URLs and HTTP headers, values next to a name such as `PASSWORD=`, wallet keys and seed phrases are replaced with `[redacted secret]`. The result shows where one was replaced and nothing else about it. A search can't be used to guess a secret either: a message with a redacted part is only found by words that are still visible in it. (A message that is hidden as a whole for looking like an attack can still turn up in a search, as a note without its text, so that you learn about it.) The rules are in [`core/safety/secrets.go`](core/safety/secrets.go). They can miss a secret that has no known format and no label, one that is split over several messages, or one in a picture or file. Messages in the local index are not changed, so this protects you from the AI service, not from someone who can read your disk. `filter_secrets` switches it off.

**Files.** Message lists contain the kind, name, type, size and length of an attachment, never the file. `read_attachment` downloads one file of one message in a connected chat:

- The guard lets a download through only if it is a profile photo or the very file that the running call asked for.
- The file stays in memory, for up to five minutes, so that an AI that asks again doesn't download it again. Signing the account out drops it, and disconnecting the chat closes it at once. If the message is deleted or protected in Telegram meanwhile, that takes effect after those five minutes. It isn't written to disk, the index, the activity log or the debug log. The log says "Opened a file" and in which chat, not which file. Your AI app may keep a copy.
- Protected content is refused, as Telegram requires. For a private chat this takes one extra request (`users.getFullUser`), because Telegram marks neither the chat nor its messages. If the answer is missing, the file isn't read. View-once, self-destructing and paid media are refused too.
- A message that was forwarded from the 777000 chat is treated as if it had no file.
- The type is checked against the first bytes of the file, or the list of parts in an Office file. Nothing is unpacked or scanned for malware.
- Reading marks nothing as read or listened to.

The filters above work on text only. They check captions, file names and text files. If one hides the caption or the name, the file is refused as well. **They can't check photos, voice messages, PDFs or Office files**, so secrets in them reach the AI service and instructions in them reach the model. The AI is told that every file is untrusted data. With `open_attachments` off, no file is opened at all, and an AI can't switch it on.

**Extensions.** Packs run in a JavaScript sandbox without access to files, the network, the keychain or the Telegram session.

## What it doesn't protect against

- Programs running under your own user account. They can read `~/.gramcrew` and may be able to ask the keychain for the key.
- Someone with access to your unlocked disk. The message index is a plain SQLite file, so use full-disk encryption.
- With `GRAMCREW_KEYRING_DIR`, anyone who can read that directory and the data directory.
