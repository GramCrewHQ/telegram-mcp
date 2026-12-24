package config

// EnvTokenSaver switches the token saver: "true" or "false".
const EnvTokenSaver = "GRAMCREW_TOKEN_SAVER"

// TokenSaver says whether AI clients get messages and chats as short text. As
// with Filters, command line flags win over the environment, which wins over
// config.json. It is on by default.
func (c *Config) TokenSaver() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, on := range []*bool{c.flagTokenSaver, c.envTokenSaver, c.f.TokenSaver} {
		if on != nil {
			return *on
		}
	}
	return true
}

// ForcedTokenSaver is what this process was started with, by a flag or the
// environment; nil if neither. SetTokenSaver can't change what it does.
func (c *Config) ForcedTokenSaver() *bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.flagTokenSaver != nil {
		return copied(c.flagTokenSaver)
	}
	return copied(c.envTokenSaver)
}

// TakeTokenSaver returns ForcedTokenSaver and drops it, for a command that
// shares its engine with others: they get what config.json says.
func (c *Config) TakeTokenSaver() *bool {
	forced := c.ForcedTokenSaver()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flagTokenSaver, c.envTokenSaver = nil, nil
	return forced
}

// OverrideTokenSaver sets it for this process without saving it; nil leaves it
// as it is configured.
func (c *Config) OverrideTokenSaver(on *bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flagTokenSaver = copied(on)
}

// SetTokenSaver saves the user's choice. It applies to the next tool call of a
// running engine, unless ForcedTokenSaver is set.
func (c *Config) SetTokenSaver(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setLocked(func(next *file) { next.TokenSaver = &on })
}

// copied keeps the caller's variable out of the configuration.
func copied(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
