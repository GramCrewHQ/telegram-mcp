package safety

import (
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// example writes a random text that the expression matches, apart from \b and the like.
func example(r *rand.Rand, re *syntax.Regexp, b *strings.Builder) {
	many := func(least, most int) {
		if most < 0 || most > least+3 {
			most = least + 3
		}
		for range least + r.Intn(most-least+1) {
			example(r, re.Sub[0], b)
		}
	}
	switch re.Op {
	case syntax.OpLiteral:
		for _, c := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 && r.Intn(4) == 0 {
				c = []rune(strings.ToUpper(string(c)))[0]
			}
			b.WriteRune(c)
		}
	case syntax.OpCharClass:
		if len(re.Rune) > 0 {
			k := 2 * r.Intn(len(re.Rune)/2)
			b.WriteRune(re.Rune[k] + rune(r.Intn(min(int(re.Rune[k+1]-re.Rune[k])+1, 90))))
		}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		b.WriteString([]string{"a", " ", "ş", "密", "\xff"}[r.Intn(5)])
	case syntax.OpCapture, syntax.OpConcat:
		for _, sub := range re.Sub {
			example(r, sub, b)
		}
	case syntax.OpAlternate:
		example(r, re.Sub[r.Intn(len(re.Sub))], b)
	case syntax.OpStar:
		many(0, -1)
	case syntax.OpPlus:
		many(1, -1)
	case syntax.OpQuest:
		many(0, 1)
	case syntax.OpRepeat:
		many(re.Min, re.Max)
	}
}

func sameAsExpression(t *testing.T, l *linear, text string) {
	t.Helper()
	want := regexp.MustCompile(l.expression).FindAllStringSubmatchIndex(text, -1)
	var got [][]int
	for m := range l.find(text) {
		got = append(got, slices.Clone(m))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%.60s\nin %q\ngot  %v\nwant %v", l.expression, text, got, want)
	}
}

// A linear expression finds what it finds on its own.
func TestLinearFindsTheSame(t *testing.T) {
	all := []*linear{
		cvv, pin, pinFirst, expiryLabeled, expiry, cvvAlone, cvvOfCard,
		codeAfter, codeService, codeYours, codeOfMine, codeTurkish, codeTurkishFirst, codeUse, codeSecret, codeFirst,
		accountLabel, accountPlain, ssn, passport, idLabel, pan,
		setupLabel, loginPair, loginLabeled, loginStart, signInLink, headerName, aboutKeys, aboutSeeds,
		credentialName, backupLabel, backupFirst, aboutBanks, otherNumber, apiName, walletName, recordField,
		apiBefore, walletBefore, otherPin, pinTold, pinOf, pinMy, otherDate, otherCode, sureCode, aboutCode,
	}
	for _, k := range keyShapes {
		all = append(all, k.re)
	}
	glue := []string{"", "", "", " ", "_", "\n", "a", "1", ":", "=", "ş", "密", "к", "é", "\xff", "-", `"`, "user", "code", "4111 1111 1111 1111"}
	for i, l := range all {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			tree, err := syntax.Parse(l.expression, syntax.Perl)
			if err != nil {
				t.Fatal(err)
			}
			if regexp.MustCompile(l.expression).MatchString("") {
				t.Fatalf("an empty text matches %s", l.expression)
			}
			r := rand.New(rand.NewSource(int64(i)))
			matches := 0
			for range 300 {
				var b strings.Builder
				for range 1 + r.Intn(4) {
					var one strings.Builder
					example(r, tree, &one)
					e := one.String()
					if r.Intn(3) == 0 {
						e = e[:r.Intn(len(e)+1)]
					}
					b.WriteString(e + glue[r.Intn(len(glue))] + glue[r.Intn(len(glue))])
				}
				sameAsExpression(t, l, b.String())
				if l.MatchString(b.String()) {
					matches++
				}
			}
			if matches < 5 {
				t.Errorf("only %d texts with a match of %s", matches, l.expression)
			}
		})
	}
}

// With too many states, a text is read in blocks.
func TestLinearWithManyStates(t *testing.T) {
	blocks := 0
	for _, re := range []string{`(?:a|b){0,40}a(?:a|b){12}c`, `c(?:a|b){12}a(?:a|b)*`, `ü(?:ä|ö){12}ä(?:ä|ö)*`, `(?:a|b)(?:a|b){13}c\b`, `\b[abä]\w{11}\bc?`, `^a|b$|(?m:^c|a$)`} {
		l := linearly(regexp.MustCompile(re))
		r := rand.New(rand.NewSource(1))
		for i := range 10 {
			letters := [][]string{{"a", "b", "ä", "ö", "c", "ü", " ", "\n", "a", "c"}, {"ä", "ö", "a", "b", "ü", "ü", "c", "\n", "ä", "ü"}}[i%2]
			var b strings.Builder
			for range 30000 {
				b.WriteString(letters[r.Intn(2)+2*(r.Intn(20)/18*r.Intn(5))])
			}
			sameAsExpression(t, l, b.String())
			read := l.read(b.String())
			blocks = max(blocks, len(read.blocks))
			read.done()
		}
	}
	if blocks < 3 {
		t.Errorf("only %d blocks", blocks)
	}
}

// Behind another match, a text can begin anew.
func TestLinearNextIn(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, re := range []string{`\b(a+)b`, `^(a|ä)b`, `(?m)^\s*(a)`, `(?:^|[^a])(b)`} {
		plain := regexp.MustCompile(re)
		l := linearly(plain)
		for range 2000 {
			var b strings.Builder
			for range r.Intn(12) {
				b.WriteString([]string{"a", "b", "ä", " ", "\n"}[r.Intn(5)])
			}
			text := b.String()
			read := l.read(text)
			for at := range len(text) + 1 {
				if at < len(text) && !utf8.RuneStart(text[at]) {
					if got, want := slices.Clone(read.nextIn(at)), read.next(at); !reflect.DeepEqual(got, want) {
						t.Fatalf("%s in %q inside a character at %d: %v, want %v", re, text, at, got, want)
					}
					continue
				}
				want := plain.FindStringSubmatchIndex(text[at:])
				for i := range want {
					want[i] += at
				}
				if got := read.nextIn(at); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s in %q behind %d: %v, want %v", re, text, at, got, want)
				}
			}
			read.done()
		}
	}
}

func TestLinearInManyGoroutines(t *testing.T) {
	s := linearly(regexp.MustCompile(`(?i)\bpass(?:word)?\s*[:=]\s*(\S+)`))
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				v := fmt.Sprint(g, "x", i)
				v = strings.ReplaceAll(v, " ", "")
				text := strings.Repeat("the pass ", g) + "password: " + v
				if m := s.first(text); m == nil || text[m[2]:m[3]] != v {
					t.Errorf("%q: %v", text, m)
				}
			}
		})
	}
	wg.Wait()
}
