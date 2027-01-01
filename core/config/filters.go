package config

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
)

// Environment variables for the filters: "true" or "false". Each kind of secrets
// has one too, such as GRAMCREW_FILTER_BANK, see EnvFilterKind.
const (
	EnvFilterSecrets       = "GRAMCREW_FILTER_SECRETS"
	EnvFilterUnsafeContent = "GRAMCREW_FILTER_UNSAFE_CONTENT"
)

// EnvFilterKind is the variable for the kind of secrets with this name.
func EnvFilterKind(name string) string { return "GRAMCREW_FILTER_" + strings.ToUpper(name) }

// FilterOverrides sets some of the filters in one place: the command line, the
// environment or config.json. Secrets stands for every kind of secrets, and On
// and Off for single ones, which win over it. What is nil or in neither stays as
// it is.
type FilterOverrides struct {
	Secrets       *bool
	UnsafeContent *bool
	On, Off       safety.Kinds
}

// SetKind switches one kind of secrets.
func (o *FilterOverrides) SetKind(k safety.Kinds, on bool) {
	o.On, o.Off = o.On&^k, o.Off&^k
	if on {
		o.On |= k
	} else {
		o.Off |= k
	}
}

// clone keeps the caller's variables out of the configuration.
func (o FilterOverrides) clone() FilterOverrides {
	o.Secrets, o.UnsafeContent = copied(o.Secrets), copied(o.UnsafeContent)
	return o
}

// or fills what o leaves open from next. Secrets in o leaves no kind open.
func (o FilterOverrides) or(next FilterOverrides) FilterOverrides {
	o.UnsafeContent = cmp.Or(o.UnsafeContent, next.UnsafeContent)
	if o.Secrets == nil {
		set := o.On | o.Off
		o.Secrets, o.On, o.Off = next.Secrets, o.On|next.On&^set, o.Off|next.Off&^set
	}
	return o
}

func (o FilterOverrides) apply(f safety.Filters) safety.Filters {
	kinds := f.Kinds()
	if o.Secrets != nil {
		kinds = 0
		if *o.Secrets {
			kinds = safety.AllKinds
		}
	}
	if o.UnsafeContent != nil {
		f.UnsafeContent = *o.UnsafeContent
	}
	return f.WithKinds(kinds&^o.Off | o.On)
}

// Agree reports whether f has every filter as o sets it.
func (o FilterOverrides) Agree(f safety.Filters) bool { return o.apply(f) == f.WithKinds(f.Kinds()) }

func filtersFromEnv(getenv func(string) string) (o FilterOverrides, err error) {
	if o.Secrets, err = switchFromEnv(getenv, EnvFilterSecrets); err != nil {
		return FilterOverrides{}, err
	}
	if o.UnsafeContent, err = switchFromEnv(getenv, EnvFilterUnsafeContent); err != nil {
		return FilterOverrides{}, err
	}
	for _, name := range safety.AllKinds.Names() {
		on, err := switchFromEnv(getenv, EnvFilterKind(name))
		if err != nil {
			return FilterOverrides{}, err
		}
		if on != nil {
			o.SetKind(safety.KindsNamed(name), *on)
		}
	}
	return o, nil
}

// filterKinds are the settings for the kinds of secrets, by name.
func (f *file) filterKinds() map[string]**bool {
	return map[string]**bool{
		"keys": &f.FilterKeys, "wallets": &f.FilterWallets, "passwords": &f.FilterPasswords,
		"codes": &f.FilterCodes, "bank": &f.FilterBank, "ids": &f.FilterIDs,
	}
}

func (f *file) filters() FilterOverrides {
	o := FilterOverrides{Secrets: f.FilterSecrets, UnsafeContent: f.FilterUnsafeContent}
	for name, on := range f.filterKinds() {
		if *on != nil {
			o.SetKind(safety.KindsNamed(name), **on)
		}
	}
	return o
}

// switchFromEnv is nil when the variable is not set.
func switchFromEnv(getenv func(string) string, name string) (*bool, error) {
	v := getenv(name)
	if v == "" {
		return nil, nil
	}
	on, err := strconv.ParseBool(v)
	if err != nil {
		return nil, fmt.Errorf("config: %s must be true or false, not %q", name, v)
	}
	return &on, nil
}

// Filters says what is hidden from the AI. Command line flags win over the
// environment, which wins over config.json. In each of them, the switch for one
// kind of secrets wins over the one for all. Everything is on by default.
func (c *Config) Filters() safety.Filters {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flags.or(c.env).or(c.f.filters()).apply(safety.DefaultFilters())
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
	return c.setLocked(func(next *file) {
		f := f.WithKinds(f.Kinds())
		next.FilterSecrets, next.FilterUnsafeContent = &f.Secrets, &f.UnsafeContent
		// Only what is off is written, so filter_secrets keeps its meaning for
		// versions that know no kinds and for kinds of later versions.
		for name, on := range next.filterKinds() {
			*on = nil
			if f.Off&safety.KindsNamed(name) != 0 {
				*on = new(bool)
			}
		}
	})
}
