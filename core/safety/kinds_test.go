package safety

import (
	"slices"
	"strings"
	"testing"
)

// Every secret is found by a kind on its own, and switching other kinds off
// doesn't change that.
func TestKindsAreIndependent(t *testing.T) {
	for name, c := range secretSamples {
		var by Kinds
		leaks := func(kinds Kinds) bool {
			got := DefaultFilters().WithKinds(kinds).Apply(c.text).Text
			return slices.ContainsFunc(c.gone, func(s string) bool { return strings.Contains(got, s) })
		}
		for i := range kindNames {
			if k := Kinds(1 << i); !leaks(k) {
				by |= k
			}
		}
		if by == 0 && name != "two in text" {
			t.Errorf("%s: no kind hides all of it", name)
		}
		for i := range kindNames {
			k := Kinds(1 << i)
			if by&k != 0 && leaks(by&^k) != (by == k) {
				t.Errorf("%s: wrong without %v", name, k.Names())
			}
		}
		if got := DefaultFilters().WithKinds(0).Apply(c.text); got.Text != c.text || got.Secrets != 0 {
			t.Errorf("%s: %q with all kinds off", name, got.Text)
		}
	}
}

func TestKindOfEachSecret(t *testing.T) {
	iban := "DE89 3704 0044 " + "0532 0130 00"
	for text, want := range map[string]Kinds{
		"sk-ant-" + "api03-abcdefghij0123456789abcdefghij":   Keys,
		"API_KEY=q8Zr4LmX2vTn7KpW":                           Keys,
		"postgres://app:" + "hunter2xyz@db.example.com/prod": Keys,
		"-----BEGIN OPENSSH PRIVATE" + " KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmU\n-----END OPENSSH PRIVATE KEY-----": Keys,
		seed24:                           Wallets,
		rawHex:                           Wallets,
		wif:                              Wallets,
		"private key: " + rawHex:         Keys | Wallets, // nobody can tell which
		"PASSWORD=hunter2xyz":            Passwords,
		"password: hunter2xyz":           Passwords,
		"PIN: 4821":                      Passwords,
		"backup codes: 1234-5678":        Passwords,
		"setup key: JBSW Y3DP EHPK 3PXP": Passwords,
		"bob@example.com:Tulip4821":      Passwords,
		"https://example.com/magic/" + "q8Zr4LmX2vTn7KpWq8Zr": Passwords,
		"Your verification code is 482193":                    Codes,
		"my login password is 482193":                         Passwords,
		"login pin: 4821":                                     Passwords,
		"OTP 482193":                                          Codes,
		"4242 4242 " + "4242 4242":                            Bank,
		"CVV: 123":                                            Bank,
		iban:                                                  Bank,
		"routing number 021000021":                            Bank,
		"SSN: 123-45-6789":                                    IDs,
		"passport: AB1234567":                                 IDs,
	} {
		var got Kinds
		for i := range kindNames {
			if DefaultFilters().WithKinds(1<<i).Apply(text).Secrets > 0 {
				got |= 1 << i
			}
		}
		if got != want {
			t.Errorf("%q is %v, want %v", text, got.Names(), want.Names())
		}
		if r := DefaultFilters().WithKinds(AllKinds &^ want).Apply(text); r.Text != text {
			t.Errorf("%q became %q", text, r.Text)
		}
	}
}

func TestKindNames(t *testing.T) {
	// The desktop app and the cloud use these names too.
	if got := strings.Join(AllKinds.Names(), " "); got != "keys wallets passwords codes bank ids" {
		t.Error(got)
	}
	if Keys.Names()[0] != "keys" || IDs.Names()[0] != "ids" || KindsNamed("bank", "future", "codes") != Bank|Codes || KindsNamed() != 0 {
		t.Error("a name belongs to another kind")
	}
}
