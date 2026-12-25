package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"golang.org/x/term"
)

const credentialsGuide = `Telegram needs an app ID to connect. Pick one of three ways:

1. Use the free GramCrew desktop app (nothing to register)
   Install it from https://gramcrew.com and scan the QR code to sign in.
   While it is running, gramcrew commands use its connection.

2. Use GramCrew Cloud (no Telegram API keys needed, free starter tier)
   Open https://app.gramcrew.com on your phone or the web. Connect your
   MCP client to https://mcp.gramcrew.com/mcp using OAuth. This runs
   separately from the local CLI.

3. Use the CLI on its own, with your own free credentials
   a. Sign in at https://my.telegram.org with your phone number.
   b. Open "API development tools" and create an app. Any name will do.
   c. Copy its api_id and api_hash, then run:

        gramcrew config set-api --id <ID> --hash <HASH>

      Leave out both options to be asked for the values, which keeps
      the hash out of your shell history.
      Or set the environment variables ` + config.EnvAPIID + ` and
      ` + config.EnvAPIHash + `.

For options 1 and 3, run your command again.`

// explain adds what to do when there are no Telegram app credentials.
func explain(err error) error {
	if errors.Is(err, config.ErrMissingCredentials) {
		return fmt.Errorf("%w.\n\n%s", err, credentialsGuide)
	}
	return err
}

func runSetAPI(args []string, in io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("config set-api", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	idText, hashText := flags.String("id", "", ""), flags.String("hash", "", "")
	usage := errors.New("usage: config set-api --id ID --hash HASH")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return usage
	}
	var id int
	var hash string
	var err error
	if len(args) == 0 {
		if f, ok := in.(*os.File); !ok || !term.IsTerminal(int(f.Fd())) {
			return usage
		}
		id, hash, err = askCredentials(in, out, func() (string, error) { return readHidden(int(in.(*os.File).Fd())) })
	} else {
		var idErr, hashErr error
		id, idErr = config.ParseAPIID(*idText)
		hash, hashErr = config.ParseAPIHash(*hashText)
		err = cmp.Or(idErr, hashErr)
	}
	if err != nil {
		return err
	}
	dir, err := config.DefaultDir(os.Getenv)
	if err != nil {
		return err
	}
	if err := engine.SetCredentials(context.Background(), dir, os.Getenv, id, hash); err != nil {
		return busy(err)
	}
	fmt.Fprintln(out, "Saved. Run `gramcrew login` to add a Telegram account.")
	if os.Getenv(config.EnvAPIID) != "" || os.Getenv(config.EnvAPIHash) != "" {
		fmt.Fprintf(out, "Note: %s and %s are set in your environment and take precedence.\n", config.EnvAPIID, config.EnvAPIHash)
	}
	return nil
}

// readHidden reads a line without showing it. Ctrl+C would otherwise leave the
// terminal without echo.
func readHidden(fd int) (string, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	interrupted, done := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupted)
	defer close(done)
	go func() {
		select {
		case <-interrupted:
			_ = term.Restore(fd, state)
			os.Exit(130)
		case <-done:
		}
	}()
	b, err := term.ReadPassword(fd)
	return string(b), err
}

// askCredentials asks for each value until it is well-formed. The hash is a
// secret, so readSecret must not show it.
func askCredentials(in io.Reader, out io.Writer, readSecret func() (string, error)) (id int, hash string, err error) {
	fmt.Fprintln(out, "Sign in at https://my.telegram.org, open \"API development tools\", create an app and copy its values here.")
	lines := bufio.NewScanner(in)
	readLine := func() (string, error) {
		if !lines.Scan() {
			return "", cmp.Or(lines.Err(), io.ErrUnexpectedEOF)
		}
		return lines.Text(), nil
	}
	ask := func(prompt string, read func() (string, error), accept func(string) error) error {
		for {
			fmt.Fprint(out, prompt)
			line, err := read()
			if err != nil {
				return err
			}
			if err = accept(line); err == nil {
				return nil
			}
			fmt.Fprintln(out, err)
		}
	}
	if err = ask("api_id: ", readLine, func(s string) (err error) { id, err = config.ParseAPIID(s); return err }); err != nil {
		return 0, "", err
	}
	if err = ask("api_hash (hidden): ", func() (string, error) {
		s, err := readSecret()
		fmt.Fprintln(out) // the Enter key was hidden too
		return s, err
	}, func(s string) (err error) { hash, err = config.ParseAPIHash(s); return err }); err != nil {
		return 0, "", err
	}
	return id, hash, nil
}
