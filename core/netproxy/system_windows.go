package netproxy

import (
	"context"
	"errors"

	"golang.org/x/sys/windows/registry"
)

func readSystem(context.Context) (System, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return System{}, nil
	}
	if err != nil {
		return System{}, err
	}
	defer k.Close()
	var failed error
	text := func(name string) string { // "" if it is not set
		v, _, err := k.GetStringValue(name)
		if err != nil && !errors.Is(err, registry.ErrNotExist) {
			failed = err
		}
		return v
	}
	on, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return System{}, err
	}
	s := parseWindows(on != 0, text("ProxyServer"), text("ProxyOverride"), text("AutoConfigURL"))
	return s, failed
}
