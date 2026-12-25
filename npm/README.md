# @gramcrew/telegram-mcp

**Local-First Safe Multi-Account Telegram MCP Gateway**

`gramcrew` lets Claude, or any other MCP client, read and search the Telegram chats you choose and save reply drafts in them. It signs in as you, runs on your computer and keeps everything there. There is no GramCrew server in between.

It can't send messages. It can't mark anything as read. Both are blocked in code before a request leaves your machine.

## Install

### Option 1: the free desktop app, nothing to register

Open [GramCrew](https://gramcrew.com), sign in and select chats. While it runs, the CLI uses its connection. Install the npm package below and skip credential setup, login and sync.

### Option 2: GramCrew Cloud (no Telegram API keys needed, free starter tier)

Open [app.gramcrew.com](https://app.gramcrew.com) on your phone or the web and select chats. Connect your MCP client to `https://mcp.gramcrew.com/mcp` using OAuth. GramCrew hosts the connection. Skip the local setup below.

### Option 3: the CLI on its own, with your own free credentials

You need Node.js 18 or newer on macOS (Apple silicon or Intel), Linux (x64 or arm64) or Windows (x64).

```bash
npm install -g @gramcrew/telegram-mcp
```

Telegram only accepts connections from a registered app. Create your own for free at [my.telegram.org](https://my.telegram.org) under **API development tools**, then:

```bash
gramcrew config set-api            # asks for your api_id and api_hash
gramcrew login --alias Work        # scan the QR code: Telegram > Settings > Devices
gramcrew serve                     # fetches your chat list, stop it with Ctrl+C
gramcrew chats                     # IDs and titles, nothing is connected yet
gramcrew allow 123456789 -100987   # connect exactly these chats
```

Can't scan a QR code? `gramcrew login --phone --alias Work` signs you in with your phone number and the 5-digit code Telegram sends you.

Add it to Claude Code:

```bash
claude mcp add gramcrew -- npx -y @gramcrew/telegram-mcp mcp
```

For Claude Desktop and most other clients, add this to the MCP settings:

```json
{
  "mcpServers": {
    "gramcrew": { "command": "npx", "args": ["-y", "@gramcrew/telegram-mcp", "mcp"] }
  }
}
```

## Agent Skills & Plugins

For local use, sign in and connect chats first. Keep `gramcrew` on your PATH for the Claude Code and Gemini CLI integrations. Choose one way to register the MCP server per client.

- Claude Code from the repository root: `claude --plugin-dir .`
- ClawHub after publication: `clawhub install gramcrew-morning-brief`
- skills.sh: `npx skills add GramCrewHQ/telegram-mcp --skill gramcrew-morning-brief`
- Hermes Agent: `hermes mcp add gramcrew --command gramcrew --args mcp` then `hermes skills install GramCrewHQ/telegram-mcp/skills/gramcrew-morning-brief`
- Gemini CLI: `gemini extensions install https://github.com/GramCrewHQ/telegram-mcp`
- Claude Desktop after the next release: open [gramcrew-telegram-mcp.mcpb](https://github.com/GramCrewHQ/telegram-mcp/releases/latest/download/gramcrew-telegram-mcp.mcpb) and choose Install. The launcher checks the downloaded binary archive against the release SHA256SUMS.txt.

The [four skills](https://github.com/GramCrewHQ/telegram-mcp/tree/main/skills) cover morning briefs, client actions, reply drafts and cross-chat search. Standalone skills need a GramCrew MCP connection.

## Safety guardrails

- **You pick the chats.** No chat is connected until you connect it. Messages of other chats are never stored or shown to the AI.
- **Login codes stay private.** Telegram's Service Notifications chat (user ID `777000`) is blocked in the code, and no setting can open it.
- **Unread badges stay.** Read receipts, view counters and "seen" calls are rejected locally.
- **Files on request.** The AI sees that a message has a file. It is downloaded only when the AI opens that one. The safety filters check text, not photos, voice messages, PDFs or Office files.
- **Drafts only.** `draft_reply` puts the text in the chat's input box, and you press send.
- **No mixed-up accounts.** If a chat exists in two of your accounts, the AI has to ask which one you mean.
- **Encrypted sessions.** Each account has its own AES-256-GCM key, derived from a master key in your OS keychain.
- **An audit log.** Every tool call is logged with the client, account, tool and result, without message text or search terms.

[SECURITY.md](https://github.com/GramCrewHQ/telegram-mcp/blob/main/SECURITY.md) covers the design and its limits.

## Local vs Cloud

| Setup | Where it runs | Clients | Availability |
|---|---|---|---|
| **Open-Source Local** (this package) | Self-hosted on your own computer or server, as a CLI or through the desktop app. Sessions and the message index stay on that machine. | Desktop and terminal MCP clients | While that machine is on |
| **GramCrew Cloud** ([gramcrew.com](https://gramcrew.com)) | On GramCrew's servers, which hold the Telegram connection for you. | MCP clients on phones and the web | 24/7 |

## What this package does

It is a small launcher without dependencies or install scripts. The first time you run it, it downloads the `gramcrew` binary of the same version from [GitHub Releases](https://github.com/GramCrewHQ/telegram-mcp/releases), checks it against the release's `SHA256SUMS.txt` and stores it in `~/.cache/gramcrew-npm` (`%LOCALAPPDATA%\gramcrew-npm` on Windows). After that it starts the stored binary directly. Delete that folder to download it again.

No Node.js, or no access to GitHub? The [main README](https://github.com/GramCrewHQ/telegram-mcp#install) covers the other ways to install it.

## License

[Apache-2.0](https://github.com/GramCrewHQ/telegram-mcp/blob/main/LICENSE)
