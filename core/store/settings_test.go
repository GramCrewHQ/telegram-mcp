package store

import (
	"context"
	"testing"
)

func TestSettingsSurviveClearAndWipe(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if v, err := s.Setting(ctx, "window_theme"); err != nil || v != "" {
		t.Fatalf("unset setting: %q %v", v, err)
	}
	if err := s.SetSetting(ctx, "window_theme", "0"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, "", "x"); err == nil {
		t.Fatal("empty key accepted")
	}
	_ = s.ClearIndex(ctx)
	_ = s.WipeAll(ctx)
	if v, _ := s.Setting(ctx, "window_theme"); v != "0" {
		t.Fatalf("a computer setting was lost with the account data: %q", v)
	}
}
