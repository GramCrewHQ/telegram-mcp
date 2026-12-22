// Package corepack embeds the built-in open-source base pack: tool metadata,
// the default SKILL.md and the ready-to-use prompts.
package corepack

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed manifest.json
var ManifestJSON []byte

//go:embed SKILL.md
var Skill []byte

//go:embed prompts.json
var promptsJSON []byte

// Prompt is a ready-to-use prompt card.
type Prompt struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Tool     string `json:"tool"`
	Prompt   string `json:"prompt"`
}

// Prompts returns the built-in prompt cards.
func Prompts() ([]Prompt, error) {
	var p []Prompt
	if err := json.Unmarshal(promptsJSON, &p); err != nil {
		return nil, fmt.Errorf("corepack: prompts.json: %w", err)
	}
	return p, nil
}
