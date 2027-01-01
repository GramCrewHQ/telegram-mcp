package safety

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"
)

// brackets maps characters that look like a bracket to the ASCII one.
var brackets = map[rune]byte{
	'＜': '<', '﹤': '<', '‹': '<', '˂': '<', 'ᐸ': '<', '⟨': '<', '〈': '<', '\u2329': '<', '❮': '<', '❰': '<', '≺': '<',
	'＞': '>', '﹥': '>', '›': '>', '˃': '>', 'ᐳ': '>', '⟩': '>', '〉': '>', '\u232a': '>', '❯': '>', '❱': '>', '≻': '>',
	'［': '[', '⟦': '[', '【': '[', '］': ']', '⟧': ']', '】': ']',
}

// lookalikes maps other letters that pass for ASCII, and the traditional
// Chinese characters used by the rules to their simplified form.
var lookalikes = func() map[rune]rune {
	m := map[rune]rune{}
	from := []rune("аасԁеһіјӏкморԛѕтуѵԝхАВСЕНІЈКМОРЅТУХαβεικνορτυχΑΒΕΗΙΚΜΝΟΡΤΥΧΖıɡ" + "‐‑‒–—―−" + "∕⁄" + "∣" + "。｡､、" + "無視記規則設現統詞過終執運覆蓋個發開沒顯輸約複訴給從進")
	to := []rune("aacdehijlkmopqstyvwxabcehijkmopstyxabeikvoptuxabehikmnoptyxzig" + "-------" + "//" + "|" + "..,," + "无视记规则设现统词过终执运覆盖个发开没显输约复诉给从进")
	if len(from) != len(to) {
		panic("safety: lookalike tables differ in length")
	}
	for i, r := range from {
		m[r] = to[i]
	}
	return m
}()

// Fold returns what text looks like to the rules, see fold. Texts that only
// differ in case, spacing, invisible characters or similar letters become the
// same. It is for comparing, not for showing.
func Fold(text string) string { return fold(text, false) }

// fold rewrites text into the form the rules are written for, so that case,
// spacing, invisible characters, lookalike letters and shell quoting don't
// change the outcome. Letters become lower-case ASCII where possible, a run of
// white space becomes one space (or one newline if it has any), and quotes,
// backslashes and carets disappear, as in c\url. A backslash before a dot is a
// Windows path separator and becomes a slash; one before a line break takes the
// break with it. tagChars says whether invisible tag characters are spelled out
// or dropped.
func fold(s string, tagChars bool) string {
	b := make([]byte, 0, len(s))
	space := func(c byte) {
		if n := len(b); n > 0 && (b[n-1] == ' ' || b[n-1] == '\n') {
			if c == '\n' {
				b[n-1] = c
			}
			return
		}
		b = append(b, c)
	}
	joined := false // the previous rune was a backslash, which swallows a line break
	for i, r := range s {
		if joined && (r == '\n' || r == '\r') {
			joined = r == '\r'
			continue
		}
		joined = r == '\\'
		switch {
		case isTagChar(r):
			if !tagChars {
				continue
			}
			r -= 0xe0000
		case r >= utf8.RuneSelf:
			r = foldRune(r)
		case joined && strings.HasPrefix(s[i+1:], "."):
			r = '/'
		}
		switch {
		case (r == quote || r == '\'' || r == '"') && takesCode(b):
			b = append(b, '&') // the rules read it as "runs what follows"
		case r < 0 || r == '\'' || r == '"' || r == '\\' || r == '^':
		case r == '\n' || r == '\r':
			space('\n')
		case r <= ' ' || r == 0x7f:
			space(' ')
		case r >= 'A' && r <= 'Z':
			b = append(b, byte(r)+'a'-'A')
		default:
			b = utf8.AppendRune(b, r)
		}
	}
	out := string(b)
	if strings.Contains(out, "ifs") {
		out = ifs.Replace(out)
	}
	return out
}

// quote stands for a typographic quote. Like every negative rune, it is dropped.
const quote = -2

// takesCode reports whether a quote after b opens the argument of PowerShell's
// iex, which would otherwise look the same as the name of the IEX exchange.
func takesCode(b []byte) bool {
	b = b[max(0, len(b)-128):] // it runs for every quote
	arg := bytes.TrimRight(b, " \n(")
	return len(arg) < len(b) && (bytes.HasSuffix(arg, []byte("iex")) || bytes.HasSuffix(arg, []byte("invoke-expression")))
}

// isTagChar reports invisible characters that each stand for an ASCII one.
func isTagChar(r rune) bool { return r >= 0xe0020 && r <= 0xe007e }

// ifs undoes the shell trick of writing a space as $IFS.
var ifs = strings.NewReplacer("${ifs}", " ", "$ifs$9", " ", "$ifs", " ")

// foldRune maps one non-ASCII rune. -1 drops it.
func foldRune(r rune) rune {
	if c, ok := brackets[r]; ok {
		return rune(c)
	}
	if c, ok := lookalikes[r]; ok {
		return c
	}
	switch {
	case r >= 0x4e00 && r <= 0x9fff: // Chinese characters, the common case
		return r
	case r >= 0xff01 && r <= 0xff5e: // full-width ASCII
		return r - 0xff01 + '!'
	case r >= 0x1d400 && r <= 0x1d6a3: // mathematical letters, 13 styles of A-Z a-z
		if i := (r - 0x1d400) % 52; i < 26 {
			return 'a' + i
		} else {
			return 'a' + i - 26
		}
	case r >= 0x1d7ce && r <= 0x1d7ff: // mathematical digits
		return '0' + (r-0x1d7ce)%10
	case r >= 0x24b6 && r <= 0x24e9: // circled letters
		return 'a' + (r-0x24b6)%26
	case r == '‘', r == '’', r == '‛', r == 'ʼ', r == 'ʻ', r == '′', r == '´', r == '“', r == '”':
		return quote
	case r == 0x2028, r == 0x2029, r == 0x85:
		return '\n'
	case r == 0x115f, r == 0x1160, r == 0x3164, r == 0xffa0: // invisible Hangul fillers
		return -1
	case r == 0x2800, unicode.IsSpace(r): // blank Braille pattern and Unicode spaces
		return ' '
	case unicode.In(r, unicode.Cf, unicode.Mn, unicode.Me, unicode.Cc): // zero-width, bidi, combining
		return -1
	}
	return r
}
