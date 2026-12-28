//go:build !darwin && !windows

package netproxy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
)

// readSystem asks GNOME, which many other desktops follow. Without it there is
// no setting to read.
func readSystem(ctx context.Context) (System, error) {
	name, err := exec.LookPath("gsettings")
	if err != nil {
		return System{}, nil
	}
	cmd := exec.CommandContext(ctx, name, "list-recursively", "org.gnome.system.proxy")
	cmd.Env = append(os.Environ(), "LC_ALL=C") // the messages below are translated
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && (bytes.Contains(exit.Stderr, []byte("No such schema")) || bytes.Contains(exit.Stderr, []byte("No schemas installed"))) {
		return System{}, nil // GNOME's settings are not on this computer
	}
	if err != nil {
		return System{}, err
	}
	if !bytes.Contains(out, []byte("org.gnome.system.proxy mode ")) {
		return System{}, errors.New("gsettings gave no proxy mode")
	}
	return parseGNOME(string(out)), nil
}
