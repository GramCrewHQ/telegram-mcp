package safety

import (
	"encoding/json"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// besideFields has fields next to a user, and the kinds that their names say.
var besideFields = []struct {
	name, value string
	kinds       Kinds
}{
	{"p", "Tulip4821", Passwords}, {"password", "Tulip4821", Passwords}, {"pin", "4821", Passwords}, {"auth", "Tulip4821", Passwords},
	{"key", "q8Zr4LmX2vTn7KpW", Keys | Wallets}, {"secret", "q8Zr4LmX2vTn7KpW", Keys | Wallets},
	{"sshKey", "q8Zr4LmX2vTn7KpW", Keys | Wallets}, {"api_key", "q8Zr4LmX2vTn7KpW", Keys}, {"token", "q8Zr4LmX2vTn7KpW", Keys}, {"cookie", "sid=q8Zr4LmX2vTn7KpW", Keys}, {"authorization", "q8Zr4LmX2vTn7KpW", Keys},
	{"wallet_key", "q8Zr4LmX2vTn7KpW", Wallets}, {"seed", "abandon1", Wallets}, {"mnemonic", "abandon1", Wallets},
	{"code", "482193", Codes | Passwords}, {"otp", "482193", Codes},
	{"cvv", "1234", Bank}, {"cvc", "1234", Bank},
}

// Only the kinds of a field itself decide whether it is hidden next to a user,
// with each choice of the user.
func TestEachFieldHasItsOwnKinds(t *testing.T) {
	field := func(name, value string) string { return `"` + name + `":"` + value + `"` }
	for shape, around := range map[string][2]string{
		"behind":      {`{"user":"bob",`, `,"city":"Lima"}`},
		"in the user": {`{"user":{"name":"bob",`, `},"city":"Lima"}`},
		"list":        {`[{"id":1,"login":"ann"},{"city":"Lima","username":"bob",`, `,"n":1}]`},
		"log":         {`INFO login {"id":7,`, `,"city":"Lima"}`},
		"object":      {`{"account":"bob","data":{`, `,"city":"Lima"}}`},
	} {
		for kinds := Kinds(0); kinds <= AllKinds; kinds++ {
			filters := DefaultFilters().WithKinds(kinds)
			check := func(fields, want string, n int) {
				t.Helper()
				in, out := around[0]+fields+around[1], around[0]+want+around[1]
				twice := func(s string) string { b, _ := json.Marshal(s); return `{"body":` + string(b) + `,"n":1}` }
				for _, text := range [][2]string{{in, out}, {twice(in), twice(out)}} {
					if got := filters.Apply(text[0]); got.Text != text[1] || got.Secrets != n {
						t.Errorf("%s with %v:\n got %s\nwant %s", shape, kinds.Names(), got.Text, text[1])
					}
				}
			}
			var all, want []string
			n := 0
			for _, f := range besideFields {
				in, out := field(f.name, f.value), field(f.name, f.value)
				hidden := 0
				if kinds&f.kinds != 0 {
					out, hidden = field(f.name, SecretPlaceholder), 1
				}
				check(in, out, hidden)
				all, want, n = append(all, in), append(want, out), n+hidden
			}
			check(strings.Join(all, ","), strings.Join(want, ","), n)
			slices.Reverse(all)
			slices.Reverse(want)
			check(strings.Join(all, ","), strings.Join(want, ","), n)
		}
	}
}

// Where reading stops can be inside a letter, which must stay whole.
func TestLettersStayWhole(t *testing.T) {
	for _, letter := range []string{"é", "密", "😀"} {
		for shift := range len(letter) {
			for name, c := range map[string]struct {
				front string
				limit int
			}{
				"field": {`{"user":"u","p":`, 4096 + len(`{"user":`)},
				"users": {`{"users":{"bob":"a","ann":`, 1024 + len(`{"users":`)},
			} {
				text := c.front + "Tulip4821" + strings.Repeat("a", shift)
				text += strings.Repeat(letter, (c.limit-len(text))/len(letter)+9)
				got := DefaultFilters().Apply(text)
				if !utf8.ValidString(got.Text) {
					t.Errorf("%s with %s behind %d: no UTF-8", name, letter, shift)
				}
				if name != "users" && got.Secrets != 1 {
					t.Errorf("%s with %s behind %d: %d secrets", name, letter, shift, got.Secrets)
				}
			}
		}
	}
}

// A file can have bytes that are no letters.
func TestBytesThatAreNoLetters(t *testing.T) {
	for _, front := range []string{`{"user":"u","p":`, `{"user":"u","p":"`, `{"login":"`, `{"accounts":{"bob":"`} {
		for _, size := range []int{1, 900, 1100, 5000} {
			DefaultFilters().Apply(front + strings.Repeat("\x80", size))
			for _, password := range []string{"Tulip4821", "ab12"} {
				if got := DefaultFilters().Apply(front + password + strings.Repeat("\x80", size)).Text; (front == `{"user":"u","p":` || front == `{"user":"u","p":"` && size < 1000) && strings.Contains(got, password[len(password)-1:]+"\x80") {
					t.Errorf("%s%s and %d bytes: the password is left", front, password, size)
				}
			}
		}
	}
}

// Only the end of a long name counts for these expressions.
func TestEndOfALongName(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	parts := []string{"password", "Password", "idempotency", "credentials", "authorization", "Authorization", "username", "userKey", "key", "Code", "id", "At", "hash", "postal", "ſecret", "_", "_", "-", "12", "1", "a", "A", "é", "密", " ", ".", "\xff"}
	for range 20000 {
		var b strings.Builder
		b.WriteString(strings.Repeat([]string{"a", "_", "é", "密", "😀", "a_"}[r.Intn(6)], r.Intn(80)))
		for range 1 + r.Intn(5) {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		key := b.String()
		for _, re := range []*regexp.Regexp{besideUser, maybeOfUser, notOfUser, regexp.MustCompile(recordField.expression)} {
			if got, want := re.MatchString(nameEnd(key)), re.MatchString(key); got != want {
				t.Fatalf("%.40s in %q: %v, want %v", re, key, got, want)
			}
		}
	}
}

// Names of users can look like those of credentials, and a field can have the
// name of two.
func TestKindsOfNamesThatLookLikeOthers(t *testing.T) {
	const password, key = "Tulip4821", "q8Zr4LmX2vTn7KpW"
	for text, want := range map[string]Kinds{
		// Any other kind may take these for a key, too.
		`{"accounts":{"monkey":"` + password + `"}}`: Passwords | Keys | Wallets, `{"users":{"mickey":"` + password + `"}}`: Passwords | Keys | Wallets, `{"user":{"donkey":"` + password + `"}}`: Passwords | Keys | Wallets,
		`{"accounts":{"cookie":"` + password + `"}}`: Passwords | Keys, `{"logins":{"token":"` + password + `"}}`: Passwords | Keys,

		`{"user":{"keystore_pw":"` + password + `"}}`: Passwords, `{"user":{"hash_pw":"` + password + `"}}`: Passwords, `{"user":{"seed_pw":"` + password + `"}}`: Passwords, `{"user":"bob","seedPw2":"` + password + `"}`: Passwords,
		`{"user":"bob","keystore_pw":"` + password + `"}`: Passwords, `{"user":"bob","pin_code":"4821"}`: Passwords, `{"user":"bob","backup_code":"1234-5678"}`: Passwords, `{"user":"bob","recovery_code":"1234-5678"}`: Passwords,
		`{"user":"bob","sms_code":"482193"}`:          Codes | Passwords,
		`{"user":"bob","wallet_token":"` + key + `"}`: Wallets, `{"user":"bob","access_token":"` + key + `"}`: Keys, `{"user":{"apikey":"` + key + `"}}`: Keys,
		// These contain a name, but the last one counts.
		`{"user":"bob","vscode_token":"` + key + `"}`: Keys, `{"user":"bob","opencode_api_key":"` + key + `"}`: Keys, `{"user":"bob","leetcode_cookie":"` + key + `"}`: Keys, `{"user":"bob","encode_key":"` + key + `"}`: Keys | Wallets,
		`{"user":"bob","seed_api_key":"` + key + `"}`: Keys, `{"user":"bob","cvv_token":"` + key + `"}`: Keys, `{"user":"bob","hotpot_password":"` + password + `"}`: Passwords, `{"user":{"otp_pw":"` + password + `"}}`: Passwords,
		`{"user":"bob","scratch_code":"1234-5678"}`: Passwords, `{"user":"bob","emergency_code":"1234-5678"}`: Passwords, `{"user":"bob","back-up_code":"1234-5678"}`: Passwords,
		`{"user":"bob","otp_secret":"` + key + `"}`: Passwords | Keys, `{"user":"bob","otp_code":"482193"}`: Codes,
		// And these don't say what they are.
		`{"user":{"seedling":"` + password + `"}}`: Passwords, `{"user":{"linseed":"` + password + `"}}`: Passwords, `{"user":{"seed_v1":"` + password + `"}}`: Passwords, `{"user":{"mnemonic_hint":"` + password + `"}}`: Passwords,
		`{"user":{"MONKEY":"` + password + `"}}`: Passwords | Keys | Wallets, `{"user":{"007monkey":"` + password + `"}}`: Passwords | Keys | Wallets, `{"user":{"john.mickey":"` + password + `"}}`: Passwords | Keys | Wallets, `{"user":{"McMickey":"` + password + `"}}`: Passwords | Keys | Wallets,
		`{"user":"bob","ſeed":"abandon1"}`: Wallets, `{"user":{"name":"bob","seed_phrase":"abandon1"}}`: Wallets, `{"user":{"name":"bob","mnemonicPhrase":"abandon1"}}`: Wallets, `{"user":{"name":"bob","recovery_phrase":"abandon1"}}`: Wallets,
	} {
		for kinds := Kinds(0); kinds <= AllKinds; kinds++ {
			if got := DefaultFilters().WithKinds(kinds).Apply(text); got.Secrets != min(1, int(kinds&want)) {
				t.Errorf("%s became %s with %v", text, got.Text, kinds.Names())
				break
			}
		}
	}
}
