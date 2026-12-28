package config

// EnvOpenAttachments says whether an AI may open photos and files: "true" or "false".
const EnvOpenAttachments = "GRAMCREW_OPEN_ATTACHMENTS"

// OpenAttachments says whether an AI may open photos and files. As with Filters,
// command line flags win over the environment, which wins over config.json. It is
// on by default. The filters check text only, so this is the switch for the rest.
func (c *Config) OpenAttachments() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, on := range []*bool{c.flagOpenAttachments, c.envOpenAttachments, c.f.OpenAttachments} {
		if on != nil {
			return *on
		}
	}
	return true
}

// ForcedOpenAttachments is what this process was started with, by a flag or the
// environment; nil if neither. SetOpenAttachments can't change what it does.
func (c *Config) ForcedOpenAttachments() *bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.flagOpenAttachments != nil {
		return copied(c.flagOpenAttachments)
	}
	return copied(c.envOpenAttachments)
}

// OverrideOpenAttachments sets it for this process without saving it; nil leaves
// it as it is configured.
func (c *Config) OverrideOpenAttachments(on *bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flagOpenAttachments = copied(on)
}

// SetOpenAttachments saves the user's choice. It applies to the next tool call of
// a running engine, unless ForcedOpenAttachments is set.
func (c *Config) SetOpenAttachments(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setLocked(func(next *file) { next.OpenAttachments = &on })
}
