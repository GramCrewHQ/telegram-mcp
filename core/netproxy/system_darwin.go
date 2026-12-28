package netproxy

import (
	"context"
	"os/exec"
)

func readSystem(ctx context.Context) (System, error) {
	out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
	if err != nil {
		return System{}, err
	}
	return parseScutil(string(out)), nil
}
