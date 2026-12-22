package config

import "testing"

func TestNumericAccountIDCannotBeShadowed(t *testing.T) {
	a := Account{ID: 42, Alias: "77"}
	if a.Matches("77") || !a.Matches("42") {
		t.Fatal("numeric selectors must refer to IDs")
	}
}
