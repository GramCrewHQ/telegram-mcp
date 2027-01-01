package safety

import (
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
			escaped := i > 0 && e.text[i-1] == '\\' && r.Intn(3) > 0
			end, ok := e.closing(i, escaped)
			if want, wantOK := (&ends{text: e.text}).closing(i, escaped); end != want || ok != wantOK {
				t.Fatalf("%q at %d, %v: %d %v, want %d %v", e.text, i, escaped, end, ok, want, wantOK)
			}
			if ok {
				closed++
			}
		}
	}
	if closed < 20000 {
		t.Errorf("only %d strings are closed", closed)
	}
}
