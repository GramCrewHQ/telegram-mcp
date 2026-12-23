package config

import (
	"cmp"
	"fmt"
	"strconv"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
)

// Environment variables for the filters: "true" or "false".
const (
	EnvFilterSecrets       = "GRAMCREW_FILTER_SECRETS"
	EnvFilterUnsafeContent = "GRAMCREW_FILTER_UNSAFE_CONTENT"
)

// FilterOverrides sets some of the filters; nil leaves one as it is.
type FilterOverrides struct {
	Secrets       *bool
	UnsafeContent *bool
}

// clone keeps the caller's variables out of the configuration.
func (o FilterOverrides) clone() FilterOverrides {
	for _, p := range []**bool{&o.Secrets, &o.UnsafeContent} {
		if *p != nil {
			v := **p
			*p = &v
		}
	}
	return o
}

// or fills what o leaves open from next.
func (o FilterOverrides) or(next FilterOverrides) FilterOverrides {
	return FilterOverrides{cmp.Or(o.Secrets, next.Secrets), cmp.Or(o.UnsafeContent, next.UnsafeContent)}
}

func (o FilterOverrides) apply(f safety.Filters) safety.Filters {
	if o.Secrets != nil {
		f.Secrets = *o.Secrets
	}
	if o.UnsafeContent != nil {
		f.UnsafeContent = *o.UnsafeContent
	}
	return f
}

// Agree reports whether f has every filter as o sets it.
func (o FilterOverrides) Agree(f safety.Filters) bool { return o.apply(f) == f }

func filtersFromEnv(getenv func(string) string) (o FilterOverrides, err error) {
	for name, to := range map[string]**bool{EnvFilterSecrets: &o.Secrets, EnvFilterUnsafeContent: &o.UnsafeContent} {
		v := getenv(name)
		if v == "" {
			continue
		}
		on, err := strconv.ParseBool(v)
		if err != nil {
			return FilterOverrides{}, fmt.Errorf("config: %s must be true or false, not %q", name, v)
		}
		*to = &on
	}
	return o, nil
}

// Filters says what is hidden from the AI. Command line flags win over the
// environment, which wins over config.json. Everything is on by default.
func (c *Config) Filters() safety.Filters {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flags.or(c.env).or(FilterOverrides{c.f.FilterSecrets, c.f.FilterUnsafeContent}).apply(safety.DefaultFilters())
}

// ForcedFilters are the filters set for this process, by flags or the
// environment. SetFilters can't change what they do.
func (c *Config) ForcedFilters() FilterOverrides {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flags.or(c.env).clone()
}

// OverrideFilters sets filters for this process without saving them.
func (c *Config) OverrideFilters(o FilterOverrides) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flags = o.clone()
}

// SetFilters saves the user's choice. It applies to the next tool call of a
// running engine, except for a filter in ForcedFilters.
func (c *Config) SetFilters(f safety.Filters) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setLocked(func(next *file) { next.FilterSecrets, next.FilterUnsafeContent = &f.Secrets, &f.UnsafeContent })
}
