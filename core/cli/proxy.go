package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/GramCrewHQ/telegram-mcp/core/config"
	"github.com/GramCrewHQ/telegram-mcp/core/engine"
	"github.com/GramCrewHQ/telegram-mcp/core/netproxy"
	"golang.org/x/term"
)

func runProxy(args []string, in io.Reader, out io.Writer) error {
	ctx := context.Background()
	if len(args) == 0 || args[0] == "test" {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		p := engine.NewProxy(cfg, keyring())
		if len(args) == 0 {
			return showProxy(p.Status(ctx), out)
		}
		s := cfg.Proxy()
		res := p.Test(ctx, engine.ProxyChoice{Mode: s.Mode, Type: s.Type, Host: s.Host, Port: s.Port, Username: s.Username})
		if res.Code != "" {
			return errors.New(res.Error)
		}
		fmt.Fprintf(out, "Telegram answers. %s\n", routeText(res.Used))
		return nil
	}
	c, err := proxyChoice(args[0])
	if err != nil {
		return err
	}
	if c.Username != "" {
		pw, err := askProxyPassword(in, out)
		if err != nil {
			return err
		}
		c.Password = &pw
	}
	dir, err := config.DefaultDir(os.Getenv)
	if err != nil {
		return err
	}
	if err := engine.SetProxy(ctx, dir, os.Getenv, keyring(), c); err != nil {
		return busy(err)
	}
	fmt.Fprintln(out, "Saved. Check it with `gramcrew proxy test`.")
	return nil
}

var errProxyUsage = errors.New("usage: proxy [auto|off|test|socks5://[USER@]HOST:PORT|http://[USER@]HOST:PORT]")

// proxyChoice reads the argument of `gramcrew proxy`. Errors never quote it:
// people paste a URL with a password.
func proxyChoice(arg string) (engine.ProxyChoice, error) {
	if arg == string(netproxy.Auto) || arg == string(netproxy.Off) {
		return engine.ProxyChoice{Mode: netproxy.Mode(arg)}, nil
	}
	u, err := url.Parse(arg)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") != "" || (u.Scheme != netproxy.SOCKS5 && u.Scheme != netproxy.HTTP) {
		return engine.ProxyChoice{}, errProxyUsage
	}
	if _, given := u.User.Password(); given {
		return engine.ProxyChoice{}, errors.New("leave the password out of the command, where others can see it. You are asked for it")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return engine.ProxyChoice{}, errProxyUsage
	}
	// A new proxy has no password unless one is typed in.
	return engine.ProxyChoice{Mode: netproxy.Manual, Type: u.Scheme, Host: u.Hostname(), Port: port, Username: u.User.Username(), Password: new(string)}, nil
}

// askProxyPassword reads it from the terminal without showing it, or from a pipe.
func askProxyPassword(in io.Reader, out io.Writer) (string, error) {
	fmt.Fprint(out, "Proxy password (hidden, Enter for none): ")
	defer fmt.Fprintln(out)
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		return readHidden(int(f.Fd()))
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && (err != io.EOF || line == "") {
		return "", errors.New("no password was given")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func showProxy(st engine.ProxyStatus, out io.Writer) error {
	fmt.Fprintf(out, "Proxy: %s\n", map[netproxy.Mode]string{
		netproxy.Auto: "automatic (your environment, then your system)", netproxy.Manual: "set by you", netproxy.Off: "off",
	}[st.Settings.Mode])
	if st.Code != "" {
		return errors.New(st.Error)
	}
	fmt.Fprintln(out, routeText(st.Current))
	return nil
}

func routeText(r netproxy.Route) string {
	from := map[string]string{netproxy.FromEnv: " from your environment", netproxy.FromSystem: " from your system"}[r.Source]
	switch {
	case r.Address != "":
		return fmt.Sprintf("Using the proxy%s: %s://%s", from, r.Type, r.Address)
	case r.Script:
		return "Connecting directly. Your system picks its proxy with a script, which GramCrew can't read; set the proxy yourself if you need one."
	}
	return "Connecting directly."
}
