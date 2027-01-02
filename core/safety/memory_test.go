package safety

import (
	"runtime"
	"strings"
	"testing"
)

// What a text allocates in total is more than what it needs at any time. Lists of
// all matches took 100 MB here.
func TestManyMatchesAreCheapInMemory(t *testing.T) {
	measuresTime(t)
	redactSecrets("password: Tulip4821", AllKinds) // prepares the expressions
	for _, s := range []struct{ unit, tail string }{
		{"a", ""}, {"ak ", "секретный ключ"}, {"ak ", ""}, {"pw ", ""}, {"sk:", ""}, {"secret:", ""}, {"ключ api", ""}, {"密码", ""}, {"备用码", ""}, {"abandon ", ""}, {"abandon ", "seed phrase"}, {"ẹ́ ", ""}, {"1234 ", "code"}, {"S1234567D ", ""},
		{"backup codes secret:dni 4111111111111111 ", ""}, {"pwd=abc123! OTP: 1234 ", ""}, {"123 ", "cvv"}, {"[1,", "private key"}, {"12/29 ", "4111111111111111"},
		{`password=\"0"user":{`, ""},
	} {
		text := strings.Repeat(s.unit, 700<<10/len(s.unit)) + s.tail
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		DefaultFilters().Apply(text)
		runtime.ReadMemStats(&after)
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 60 {
			t.Errorf("%q takes %d MB", s.unit+s.tail, mb)
		} else {
			t.Logf("%q takes %d MB", s.unit+s.tail, mb)
		}
	}
}
