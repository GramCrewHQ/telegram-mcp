// Command gramcrew connects Telegram to your own AI: sign-in, chat allowlist,
// daemon and MCP server. It builds with CGO_ENABLED=0.
package main

import (
	"os"

	"github.com/GramCrewHQ/telegram-mcp/core/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
