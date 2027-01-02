package safety

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// An ending has no limit. Turkish words have long ones, and people leave spaces
// out.
func TestNamesHaveAnyEnding(t *testing.T) {
	key, number := "q8Zr4LmX2v"+"Tn7KpW", "1234567890"
	for name, value := range map[string]string{
		"gizli anahtarlarımızdakilerdenmiş": key, "gizli anahtarlarınızınkilerden": key, "api anahtarlarınızdakilerdenmiş": key, "cüzdan anahtarlarınızdakilerdenmiş": key, "kurulum anahtarlarınızdakilerdenmiş": "JBSW Y3DP EHPK 3PXP",
		"hesap numaralarınızdakilerden": number, "banka hesabımızdakilerdenmişçesine": number, "kimlik numaralarınızdakilerdenmiş": "12345678901", "pasaportlarınızdakilerdenmiş": "U12345678", "yedek kodlarınızdakilerdenmiş": "a1b2-c3d4",
		"секретнейшимипользовательскими ключами": key, "ключами" + strings.Repeat("пользователя", 9) + " доступа": key, "ключ" + strings.Repeat("пользователя", 9) + " от кошелька": key, "api ключ" + strings.Repeat("пользователя", 9): key,
		"резервныевосстановительныепользовательские коды": "a1b2c-3d4e5", "код" + strings.Repeat("пользователя", 9) + " восстановления": "a1b2c-3d4e5", "паспортгражданинароссийскойфедерации": "4510 123456",
	} {
		if s := name + ": " + value; strings.Contains(DefaultFilters().Apply(s).Text, value) {
			t.Errorf("%q leaked", s)
		}
	}
}

// A sign or a :// far behind a name counts as in passwordLike.
func TestPasswordLikeInOneWord(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	parts := []string{"a", "abc", "9", "!", "://", ":/", "/", "密", "\"", "abcdefgh"}
	for range 20000 {
		var b strings.Builder
		for range r.Intn(12) {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		e, n := ends{text: b.String()}, b.Len()
		for range 4 {
			end := n - r.Intn(2)*min(n, 3)
			v := span{r.Intn(end + 1), end}
			if got, want := e.passwordLike(v), passwordLike(e.text[v.start:v.end]); got != want {
				t.Fatalf("%q at %v: %v, want %v", e.text, v, got, want)
			}
		}
	}
}

// Quotes that don't close one string don't close the next one, either.
func TestClosingInOneLine(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	parts := []string{"a", "é", "密", " ", `"`, `"`, `'`, `'`, "`", `\`, `\`, `\"`, `\'`, "\n", strings.Repeat("a", 254), strings.Repeat("a b ", 64)}
	closed := 0
	for range 20000 {
		var b strings.Builder
		for range r.Intn(24) {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		e := ends{text: b.String()}
		for i := range len(e.text) {
			if strings.IndexByte("\"'`", e.text[i]) < 0 || r.Intn(4) == 0 {
				continue
			}
			n := []int{0, 1, 3}[r.Intn(3)]
			end, ok := e.closing(i, n)
			if want, wantOK := (&ends{text: e.text}).closing(i, n); end != want || ok != wantOK {
				t.Fatalf("%q at %d behind %d: %d %v, want %d %v", e.text, i, n, end, ok, want, wantOK)
			}
			if ok {
				closed++
			}
		}
	}
	if closed < 10000 {
		t.Errorf("only %d strings are closed", closed)
	}
}

// People leave accents out, and use tabs or several spaces. Old letters count,
// too: "ſ" is an s.
func TestLabelsAsPeopleTypeThem(t *testing.T) {
	const key = "aB1cD2eF3gH4iJ5k"
	for label, value := range map[string]string{
		"cle portefeuille: ": key, "cle wallet: ": key, "cle acces: ": key, "cle = ": "JBSW Y3DP EHPK 3PXP",
		"ma thông báo truy cập: ": key, "ma xác minh: ": "123456", "ma đăng nhập: ": "123456",
		"rg  : ": "12345678", "rg\t: ": "12345678", "use\t": "123456 to sign in", "ſecret: ": "Abc12345!", "paſſword: ": "Abc12345!",
	} {
		if got := DefaultFilters().Apply(label + value).Text; strings.Contains(got, value) {
			t.Errorf("%q leaked", got)
		}
	}
}

// What is read of an object and of a name has a limit, but a password behind it
// must not get lost.
func TestPasswordsAtTheLimits(t *testing.T) {
	const password = "Pass123!"
	fields := func(size int) string {
		var b strings.Builder
		for i := 0; b.Len() < size; i++ {
			fmt.Fprintf(&b, `"k%d":"abc",`, i)
		}
		return b.String()
	}
	for size := 200; size <= 400; size += 7 {
		for _, s := range []string{`login {"a"user{"` + strings.Repeat("b", size) + `":"` + password + `"}`, `login {"a"user{` + strings.Repeat("b", size) + `"bob":"` + password + `"}}`} {
			if strings.Contains(DefaultFilters().Apply(s).Text, password) {
				t.Errorf("leaked behind a name of %d", size)
			}
		}
	}
	for _, size := range []int{100, 256, 260, 300, 500} {
		for _, value := range []int{0, 200, 256, 260, 400} {
			for name, field := range map[string]string{`login {"a"user{"`: "bob", `login {"a"user_`: "pw", `login {"a"login{"x"user_`: "pw"} {
				s := name + strings.Repeat("b", size) + `":"` + strings.Repeat("x", value) + `","` + field + `":"` + password + `"}`
				if strings.Contains(DefaultFilters().Apply(s).Text, password) {
					t.Errorf("leaked behind %s, a name of %d and a value of %d", name, size, value)
				}
			}
		}
	}
	for size := 900; size <= 1000; size += 7 {
		if s := `{"accounts":{` + fields(size) + `"z":"{\"bob\":\"` + password + `\"}"}}`; strings.Contains(DefaultFilters().Apply(s).Text, password) {
			t.Errorf("leaked behind %d bytes of fields", size)
		}
	}
	// The object around this one is too long to be read. Where reading it stops,
	// a password can still be cut, so these are a little shorter.
	for spaces := 0; spaces < 100; spaces += 3 {
		field := `"value"` + strings.Repeat(" ", spaces) + `:"` + password + `"}`
		for short := 12; short < 40; short++ {
			object := `{ ` + strings.Repeat("x", objectSize-short-2-len(field)) + field
			if s := `"secret":{ "a":"b", "secret":` + object; strings.Contains(DefaultFilters().Apply(s).Text, password) {
				t.Errorf("leaked from an object of %d bytes with %d spaces", len(object), spaces)
			}
		}
	}
}

// Only so much is read behind a user, and the next one near that end is read on,
// however often the text in front of it was read.
func TestUserNearTheLimit(t *testing.T) {
	const password = "Pass123!"
	for _, inner := range []int{0, 1, 2, 3, 5} {
		for _, in := range []string{"p", "n"} {
			for size := 3000; size < 4300; size += 50 {
				s := `{"user":"0","` + in + `":{` + strings.Repeat(`"a":"x\"user\":1,\"p\":{",`, inner)
				for len(s) < size {
					s += `"pad":"` + strings.Repeat("x", min(400, size-len(s))) + `",`
				}
				s += `"user":"alice"},"tail":"` + strings.Repeat("y", 180) + `","p":"` + password + `"}`
				if strings.Contains(DefaultFilters().Apply(s).Text, password) {
					t.Errorf("%d users in %q, %d bytes: the password is left", inner, in, size)
				}
			}
		}
	}
}
