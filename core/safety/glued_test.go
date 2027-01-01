package safety

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// linkingWords are all words that a rule accepts between a label and its value,
// taken from the rules, so a new one is tested as well. The last ones are no
// such words, but short and common.
func linkingWords(t *testing.T) []string {
	text := strings.NewReplacer(`\x{e0}`, "à", `\s`, " ", `\t`, " ", `\b`, " ", `\n`, " ", `\p{L}`, " ", `\d`, " ").Replace(told + " " + verb + " " + whose + " " + itIs)
	words := append(regexp.MustCompile(`\p{L}+`).FindAllString(text, -1), "a", "an", "the", "no", "my", "se", "il", "das", "las")
	words = slices.DeleteFunc(words, func(w string) bool { // Chinese, Japanese and Korean end a value
		return strings.ContainsFunc(w, func(r rune) bool { return r >= 0x2e80 })
	})
	slices.Sort(words)
	words = slices.Compact(words)
	for _, w := range []string{"is", "was", "es", "est", "ist", "to", "de", "la", "là", "é", "adalah", "это", "هو", "as", "now", "anda", "saya"} {
		if !slices.Contains(words, w) {
			t.Fatalf("%q is missing in %q", w, words)
		}
	}
	return words
}

func title(s string) string {
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// A value can begin with the letters of a word that may stand in front of it:
// "password lab123", "Passport IS123456". All of it is the value.
func TestValuesThatBeginLikeALinkingWord(t *testing.T) {
	hidden := func(t *testing.T, front, value string) {
		t.Helper()
		if got := DefaultFilters().Apply(front + value + " ok?").Text; got != front+SecretPlaceholder+" ok?" {
			t.Errorf("%q became %q", front+value, got)
		}
	}
	for _, word := range linkingWords(t) {
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			ascii := !strings.ContainsFunc(word, func(r rune) bool { return r >= 0x80 })
			for _, w := range slices.Compact([]string{word, title(word), strings.ToUpper(word)}) {
				for _, tail := range []string{"1234x", "b12345", "ptop2026!", "-x2026", "_x2026", ".x2026", "!2026x", "@2026x", "#2026x", "/x2026"} {
					for _, front := range []string{"password ", "my password ", "password is ", "password is now ", "Password: ", "password=", "Passwort ", "contraseña ", "La contraseña es ", "mot de passe ", "A senha é ", "Kata sandi ", "Kata sandi saya ", "Mật khẩu ", "Mật khẩu là ", "Mật khẩu của tôi là ", "şifre ", "пароль ", "كلمة المرور ", "كلمة المرور هي ", "密码 ", "密码是"} {
						hidden(t, front, w+tail)
					}
				}
				for _, front := range []string{"token ", "my token is ", "API key ", "API key is ", "API 密钥 ", "secret key ", "Kunci API ", "Khóa API là ", "clave de API "} {
					hidden(t, front, w+"9xK2mP7qR4vT8wZ3")
				}
				for _, s := range []string{"API key " + w + "unch2026!", "123456 " + w + "ter verification code", "123456 " + w + "ter codes: mã xác minh"} {
					if got := DefaultFilters().Apply(s).Text; got != s {
						t.Errorf("%q became %q", s, got)
					}
				}
				if !ascii {
					continue
				}
				upper, lower := w == strings.ToUpper(w), w == strings.ToLower(w)
				for _, front := range []string{"Passport ", "passport number ", "Passport: ", "Passport is ", "Passport of Bob is ", "Passport of Bob: ", "护照 ", "Hộ chiếu ", "Hộ chiếu là ", "Paspor saya "} {
					if upper && len(w) <= 4 || lower && len(w) <= 3 {
						hidden(t, front, w+"123456")
					}
				}
				for _, front := range []string{"National ID ", "Driver's license ", "Driver's license is ", "CCCD ", "Ausweisnummer "} {
					if (upper || lower) && len(w) <= 5 {
						hidden(t, front, w+"12345678")
					}
				}
				if upper || lower {
					key := "b7cdefghijklmnopqrstuvwxyz234567"[:32-len(w)]
					if upper {
						key = strings.ToUpper(key)
					}
					for _, front := range []string{"TOTP secret ", "2FA secret is ", "两步验证密钥 ", "Setup key ", "Kunci penyiapan "} {
						hidden(t, front, w+key)
					}
				}
				if len(w) <= 5 && w == word {
					hidden(t, "Backup codes: ", (w + "4b7c9")[:5]+"-x9y8z "+"k3m4n-p5q6r")
				}
			}
		})
	}
}

// The word in front of "your" doesn't take the value with it.
func TestValueInFrontOfMine(t *testing.T) {
	for in, want := range map[string]string{
		"Kata sandi Tulip4821 saya ganti":   "Kata sandi # saya ganti",
		"Kata sandi laptop saya Tulip4821":  "Kata sandi laptop saya #",
		"Mật khẩu Tulip4821 của tôi":        "Mật khẩu # của tôi",
		"The password is now!2026":          "The password is #",
		"password is\"Tulip 4821\"":         "password is\"#\"",
		"Your code is482193":                "Your code is#",
		"Mã xác minh là482193":              "Mã xác minh là#",
		"Palavra-passe: Tulip4821":          "Palavra-passe: #",
		"A palavra-passe é Tulip4821":       "A palavra-passe é #",
		"Palavra-passe do wifi: Tulip4821":  "Palavra-passe do wifi: #",
		"Mã truy cập của bạn là 482193":     "Mã truy cập của bạn là #",
		"Mã truy cập của bạn là 4821":       "Mã truy cập của bạn là #",
		"Mã truy cập của bạn là 48219":      "Mã truy cập của bạn là #",
		"Mã truy cập của tôi: 4821 nhé":     "Mã truy cập của tôi: # nhé",
		"كلمة المرور لـGoogle: Tulip4821":   "كلمة المرور لـGoogle: #",
		"كلمة المرور لحسابك: Tulip4821":     "كلمة المرور لحسابك: #",
		"Mã truy cập 4821":                  "Mã truy cập #",
		"Ma truy cap 48219 nhé":             "Ma truy cap # nhé",
		"Mã truy cập 482193":                "Mã truy cập #",
		"Mã truy cập: 4821":                 "Mã truy cập: #",
		"Ma truy cap wifi: Tulip4821":       "Ma truy cap wifi: #",
		"Mã truy cập API: q8Zr4LmX2vTn7KpW": "Mã truy cập API: #",
	} {
		if got := strings.ReplaceAll(DefaultFilters().Apply(in).Text, SecretPlaceholder, "#"); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
	// An API key that begins with digits is no PIN.
	api := "Mã truy cập API của bạn là 4852fktLrxy8cLpQ"
	if got := DefaultFilters().WithKinds(Passwords).Apply(api).Text; got != api {
		t.Errorf("%q became %q with only passwords", api, got)
	}
	// "Mã truy cập" is a password and no one-time code.
	for _, in := range []string{"Mã truy cập của bạn là 482193", "Mã truy cập: 482193", "Mã truy cập của bạn là 4821"} {
		if got := DefaultFilters().WithKinds(Codes).Apply(in); got.Secrets != 0 {
			t.Errorf("%q became %q with only codes", in, got.Text)
		}
	}
	for _, s := range []string{"Esqueci a palavra-passe", "A palavra-passe deve ter 8 caracteres", "Quên mã truy cập", "Mã truy cập hết hạn năm 2027"} {
		if got := DefaultFilters().Apply(s); got.Text != s {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
}
