package corepack

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAssetsAreValid(t *testing.T) {
	var m struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(ManifestJSON, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Tools) != 6 {
		t.Fatalf("want 6 tools, got %d", len(m.Tools))
	}
	p, err := Prompts()
	if err != nil || len(p) != 4 {
		t.Fatalf("%v %d", err, len(p))
	}
	if !bytes.HasPrefix(Skill, []byte("---\nname: gramcrew-telegram")) {
		t.Fatal("SKILL.md front matter missing")
	}
}
