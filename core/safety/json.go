package safety

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// This file finds where a value ends in JSON. Without spaces a whole file is one
// word, so a value must not go on until the next space.

const (
	credentialWords = `pass|password|passwd|pwd|token|secret|cookie|seed|mnemonic|pin|otp|cvv2?|cvc2?|authorization`
	humps           = `Pw|Psw|Pswd|Passw|Creds?|Credentials?|Pass|Password|Passwd|Pwd|Token|Secret|Cookie|Seed|Mnemonic|Pin|PIN|Otp|OTP|Cvv|CVV|Cvc|CVC|Authorization`
)

var (
	// bareValue is a value of JSON without quotes, with the field or the bracket
	// behind it. Group 1 is a word that is no secret, group 2 a number.
	bareValue = regexp.MustCompile(`^(?i:(true|false|null|none|nil|undefined|\{\})|(-?\d+(?:\.\d+)?))(?:[,;]\\{0,3}["'][^"'\\\n]{0,64}\\{0,3}["']\s*:|[,;][A-Za-z_$][\w$.-]*:\S|[}\])]+(?:[,;}\])]|$))`)

	// endOfString is the quote that ends a string, with what only JSON has behind
	// it. A password can have a quote and a comma, too.
	endOfString = `\\{0,3}["'](?:,\\{0,3}["'{\[]|,(?:true|false|null|-?\d+(?:\.\d+)?)[,}\]]|[}\]]+(?:[,;]|$)|$)`
	stringEnd   = regexp.MustCompile(endOfString)

	// fieldOf is the rest of a field's name behind "user" or "login", up to where
	// its value starts. What has a name in quotes, as in login "bob": ..., doesn't
	// match.
	fieldOf      = regexp.MustCompile(`^([\w.-]*)\\{0,3}["'][ \t]*:[ \t]*(?:\\{0,3}["']|[\[{\d-]|(?i:true|false|null|none)[,}\]\s])`)
	objectBehind = regexp.MustCompile(`^[\[{][\[{ ]*\\{0,3}["']`)
	// Fields that hold a name and a password in one string.
	pairField = regexp.MustCompile(`(?i)^(?:s|[_-]?(?:data|info|details?|creds?|credentials?|string|pair))?$`)
	pairValue = regexp.MustCompile(`^[^\s/|:;,=\\]+[ \t]*[:/|;,=\\][ \t]*(\S+)(.*)$`)
	// Names of a credential next to a user, where short ones have a meaning, too.
	// What is called like the second ones is often a plain word.
	besideUser  = regexp.MustCompile(`(?i)^(?:.*[_-])?(?:p|pw|pas|pasw|psw|pswd|passw|passwrd|parol|clave|mdp|creds?|credentials?|` + credentialWords + `)(?:[_-]?\d{1,2})?$|[a-z](?-i:` + humps + `)(?:[_-]?\d{1,2})?$`)
	maybeOfUser = regexp.MustCompile(`(?i)^(?:.*[_-])?(?:auth|key|code|hash)(?:[_-]?\d{1,2})?$|[a-z](?:Key|Code|Auth)$`)
	notOfUser   = regexp.MustCompile(`(?i)(?:zip|post(?:al)?|country|coupon|promo|discount|referral|area|status|error|err|exit|reason|response|lang(?:uage)?|currency|product|colou?r|region|state|city|bar|qr|public|pub|primary|foreign|sort|partition|cache|idempotency|git|commit|block|tx|file|content)[_-]?(?:code|key|hash)$`)
	lettersOnly = regexp.MustCompile(`^[A-Z]?[a-z]+(?:[ _-][A-Za-z]?[a-z]+)*$`)
	neverAPair  = regexp.MustCompile(`(?i)(?:time|date|at|created|updated|ur[il]|agent|avatar|photo)$`)
	// An object of users: {"accounts":{"bob":"..."}}
	nameField  = regexp.MustCompile(`(?i)^(?:name|nick|login|user|username|handle|slug)$`)
	userObject = regexp.MustCompile(`(?i)^(?:s|[_-]?(?:list|map|pairs?|creds?|credentials?|logins?|accounts?|passwords?|data|dict))?$`)
	// A field of a user, so its object is no list of names with passwords.
	recordField = linearly(regexp.MustCompile(`^(?i:(?:.*[_-])?(?:id|uuid|guid|name|first|last|nick|login|user|username|handle|slug|e?-?mail|phone|type|kind|role|status|state|created|updated|at|date|time|lang|language|locale|country|city|address|url|uri|avatar|photo|hash|version|plan|key|ref|tag|code|device|ip|agent))$|[a-z](?:Id|Name|At|Url|Date|Time|Type|Code|Agent)$`))
)

// quoteAt returns where the quote is that opens a string at i, and the number of
// backslashes in front of it: one in JSON that is itself a string of JSON, three
// if that is one, too.
func quoteAt(text string, i int) (open, escapes int, ok bool) {
	for open = i; open < len(text) && open < i+3 && text[open] == '\\'; open++ {
	}
	return open, open - i, open-i != 2 && open < len(text) && strings.IndexByte("\"'`", text[open]) >= 0
}

// closes reports that the quote behind n backslashes ends a string that opened
// with so many escapes. Others are in the value: in \"a\\\"b\", the second one.
func closes(n, escapes int) bool { return n%(2*escapes+2) == escapes }

// jsonString returns what is between the quotes at i, which may be escaped, and
// where the text goes on. ok is false if nothing closes them nearby.
func jsonString(text string, i int) (v span, next int, ok bool) {
	open, escapes, ok := quoteAt(text, i)
	if !ok || text[open] == '`' {
		return span{}, i, false
	}
	n := 0 // the backslashes in front of k
	for k := open + 1; k < min(len(text), open+1024); k++ {
		switch {
		case text[k] == '\n':
			return span{}, i, false
		case text[k] == '\\':
			n++
			continue
		case text[k] == text[open] && closes(n, escapes):
			return span{open + 1, k - escapes}, k + 1, true
		}
		n = 0
	}
	return span{}, i, false
}

// atStringEnd reports that what follows the string that ends at i is JSON.
func atStringEnd(text string, i int) bool {
	m := stringEnd.FindStringIndex(text[i:min(len(text), i+80)])
	return m != nil && m[0] == 0
}

// jsonEnd is where the string of JSON ends that v is a part of, or -1 if none
// does. A password can have a quote and a comma, too, so the quote must be the
// same as the one in front, and as escaped.
func jsonEnd(text string, v span) int {
	cut := v.end == len(text) // maybe in the middle of a string
	if !cut && !strings.ContainsAny(text[v.start:v.end+1], `"'`) {
		return -1
	}
	quote, escapes := byte(0), 0
	for at := v.start; at < v.end; {
		m := stringEnd.FindStringIndex(text[at:min(len(text), v.end+80)]) // what follows can be behind v
		if m == nil || at+m[0] >= v.end {
			break
		}
		if quote == 0 {
			if quote, escapes = openedBy(text, v.start); quote == 0 {
				return -1
			}
		}
		end := at + m[0]
		q := end
		for text[q] == '\\' {
			q++
		}
		n := 0
		for q-n-1 >= v.start && text[q-n-1] == '\\' {
			n++
		}
		if text[q] == quote && closes(n, escapes) {
			return q - escapes
		}
		at = q + 1
	}
	if cut {
		if quote, _ := openedBy(text, v.start); quote != 0 {
			return v.end
		}
	}
	return -1
}

// openedBy is the quote that opens the string of JSON around i, and how often it
// is escaped. An apostrophe opens none.
func openedBy(text string, i int) (quote byte, escapes int) {
	from := max(0, i-1024)
	from += strings.LastIndexByte(text[from:i], '\n') + 1
	for k := i; ; {
		n := strings.LastIndexAny(text[from:k], "\"'")
		if n < 0 {
			return 0, 0
		}
		k = from + n
		at := k
		for at > from && text[at-1] == '\\' {
			at--
		}
		front := strings.TrimRight(text[max(from, at-8):at], " \t\n")
		if front == "" && at == 0 || front != "" && strings.IndexByte("[{,:(=", front[len(front)-1]) >= 0 {
			if _, next, ok := jsonString(text, at); ok && next <= i { // closed before i
				return 0, 0
			}
			return text[k], k - at
		}
	}
}

// objectSize is the most that is read of an object.
const objectSize = 4096

// objectEnd is where the object at i ends, or 0 if it is longer than limit.
func objectEnd(text string, i, limit int) int {
	depth := 0
	for k := i; k < min(len(text), i+limit); k++ {
		switch text[k] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return k + 1
			}
		case '\n':
			return 0
		case '\\', '"', '\'':
			if _, next, ok := jsonString(text, k); ok {
				k = next - 1
			} else if _, _, quote := quoteAt(text, k); quote { // too long to know
				return 0
			}
		}
	}
	return 0
}

var fourDigits = regexp.MustCompile(`^\d{4,}$`)

// bareToken is how long the number, word or name without quotes at the start of
// text is. An expression for it took a third of the time of the slowest texts.
func bareToken(text string) int {
	if n := strings.IndexAny(text, " \t\n\f\r,:\"'{}[]"); n >= 0 {
		return n
	}
	return len(text)
}

// openString is the rest of the line behind a quote that nothing closes, as in a
// file that was cut.
func openString(text string, open, limit int) (v span, next int) {
	rest, _, _ := strings.Cut(text[open+1:limit], "\n")
	end := wholeLetters(text, open+1, open+1+len(rest))
	return span{open + 1, end}, end
}

// wholeLetters is end, or where the letter begins that it is in. The text can also
// have bytes that are no letters.
func wholeLetters(text string, start, end int) int {
	for i := end - 1; i >= max(start, end-utf8.UTFMax); i-- {
		if utf8.RuneStart(text[i]) {
			if _, n := utf8.DecodeRuneInString(text[i:]); i+n > end {
				return i
			}
			break
		}
	}
	return end
}

// marks has for each byte of a text, if something began there, how much was looked
// for. The bits above it count how often that was lowered.
type marks []byte

const (
	noPlace    = iota
	anyPlace   // only what has a name of its own
	valuePlace // the value of a wanted field
	allPlace   // all, to the end of what was read
	timeLowered
)

// add reports whether less was looked for at i before, and marks it.
func (m marks) add(i int, place byte) bool {
	if m[i]%timeLowered >= place {
		return false
	}
	m[i] = m[i]/timeLowered*timeLowered + place
	return true
}

// lower lets others read a part again that want more than place. There can be
// many of them in one text, so after three times that is enough.
func (m marks) lower(from, to int, place byte) {
	for i := from; i < to; i++ {
		if got := m[i] % timeLowered; got > place && m[i] < 3*timeLowered {
			m[i] += timeLowered + place - got
		}
	}
}

// remove lets anybody read a part again. It has no limit, so it is only for the
// end of a long part that was read.
func (m marks) remove(from, to int) {
	for i := from; i < to; i++ {
		m[i] -= m[i] % timeLowered
	}
}

// A wantedKey tells whether the value of a field is looked for, and whether all
// in it is, if it is an object.
type wantedKey func(key string) (value, all bool)

// fields calls do for each value of the JSON in text[i:limit] that is no object
// and no list, also in JSON that is a string itself. It reads until the first
// space: with spaces, a file is no single word, and other rules find its secrets.
// depth is 0 for the neighbors of i.
func fields(text string, i, limit int, do func(key string, v span, depth int)) {
	r := fieldReader{text: text, do: func(key string, _, _, _ bool, v span, depth int) { do(key, v, depth) }}
	r.read(i, limit, limit+1024, false)
}

// A fieldReader calls do for the values of fields. in is set in the object of a
// field of which all is wanted.
type fieldReader struct {
	text   string
	wanted wantedKey // or nil
	// seen has what was read before, or is nil. Where something began then, the
	// same follows, so it stops. That isn't so for what is merely behind such a
	// place: a quote too much, and the strings are between the strings.
	seen marks
	do   func(key string, in, value, all bool, v span, depth int) // value and all are what wanted says
}

// read reads JSON that is a string itself up to most, since it can begin in front
// of limit and end behind it. What is in such a string must end there, too. In
// broken JSON, each string could go on behind the one around it, and twice as many
// ways to read them with each step.
//
// It returns where it stopped, and where the first object or list ended, or 0.
func (r *fieldReader) read(i, limit, most int, in bool) (stop, closed int) {
	text := r.text
	key, depth := "", 0
	value, all := false, false // of key
	outer, since := in, 0      // in is outer again in front of depth since
	from := 0                  // where in began
	for i < limit && !isSpace(text[i]) {
		if r.seen != nil {
			place := byte(anyPlace)
			if in {
				place = allPlace
			} else if value {
				place = valuePlace
			}
			if !r.seen.add(i, place) {
				return i, closed
			}
		}
		switch text[i] {
		case '{', '[':
			depth++
			if !in && all {
				in, since, from = true, depth, i
			}
			i++
			continue
		case '}', ']':
			if depth--; depth < since && in && !outer {
				if in = false; r.seen != nil {
					r.seen.lower(from, i+1, valuePlace) // others can want all behind it, too
				}
			}
			if depth == 0 && closed == 0 {
				closed = i + 1
			}
			key, value, all = "", false, false
			i++
			continue
		}
		v, next, ok := jsonString(text, i)
		if !ok {
			n := bareToken(text[i:limit])
			if open, _, quote := quoteAt(text, i); quote && open < limit && n == 0 {
				if v, next = openString(text, open, limit); next-open > 1000 { // not cut, but long
					return i, closed
				}
			} else if n == 0 {
				i++
				continue
			} else {
				v, next = span{i, wholeLetters(text, i, i+n)}, i+n
			}
		}
		if strings.HasPrefix(text[next:], ":") {
			if key = text[v.start:v.end]; r.wanted != nil {
				value, all = r.wanted(key)
			}
		} else if inner := strings.TrimLeft(text[v.start:v.end], "["); next > v.end && strings.HasPrefix(inner, "{") {
			end := min(v.end, most)
			if stop, closed := r.read(v.start, end, end, in || all); stop >= end && closed != end && r.seen != nil {
				r.seen.lower(v.start, end, noPlace) // not one object, so maybe an apostrophe and no string, and the fields go on behind it
			} else if all && !in && r.seen != nil {
				r.seen.lower(v.start, end, valuePlace)
			}
		} else {
			r.do(key, in, value, all, v, depth)
		}
		i = next
	}
	return i, closed
}

// besideSpans finds the credentials of these kinds in the fields behind a user,
// whose value is at i: {"user":"bob","p":"..."}. seen has what was read for the
// users in front of it.
func besideSpans(text string, i int, kinds Kinds, seen marks) (found []span) {
	wanted := func(key string) (value, all bool) {
		if kinds|IDs != AllKinds && kinds&besideKind(key) == 0 {
			return false, false
		}
		all = besideUser.MatchString(nameEnd(key))
		return all || maybeBesideUser(key), all
	}
	r := fieldReader{text: text, wanted: wanted, seen: seen, do: func(key string, in, value, all bool, v span, _ int) {
		got := text[v.start:v.end]
		if !literal(got) || notValues.MatchString(got) || len(got) < 4 && !shortPassword(got) {
			return
		}
		if all || in && !recordField.MatchString(nameEnd(key)) || (value || in && maybeBesideUser(key)) && (secretLike(got) || len(got) >= 8 && !lettersOnly.MatchString(got)) {
			found = append(found, v)
		}
	}}
	limit := min(len(text), i+4096)
	if end, _ := r.read(i, limit, limit+1024, false); end >= i+4096 { // there is more, so read enough for the fields behind the next user
		seen.remove(end-1024, min(len(text), limit+1024))
	}
	return found
}

// nameEnd is enough of a field's name for besideUser, maybeOfUser, notOfUser and
// recordField: a few letters at its end, or behind a sign there. Broken JSON can
// have many names of a thousand bytes.
func nameEnd(key string) string { return key[max(0, len(key)-64):] }

func maybeBesideUser(key string) bool {
	key = nameEnd(key)
	return maybeOfUser.MatchString(key) && !notOfUser.MatchString(key)
}

// besideKind is what a field next to a user holds by its name. The last word
// says it: a vscode_token is no code.
func besideKind(key string) Kinds {
	name := lowerCase(nameEnd(key))
	word, end := "", 0
	for _, w := range []string{"pass", "pwd", "otp", "cvv", "cvc", "seed", "mnemonic", "code", "token", "cookie", "authorization", "secret", "key", "hash"} {
		if i := strings.LastIndex(name, w); i >= 0 && i+len(w) > end {
			word, end = w, i+len(w)
		}
	}
	otp := strings.Contains(name, "otp")
	switch {
	case phraseAtEnd.MatchString(name):
		return Wallets
	case word == "", word != "otp" && containsAny(name, []string{"pass", "pwd"}), passwordAtEnd.MatchString(nameEnd(key)):
		return Passwords
	case word == "otp", word == "code" && otp:
		return Codes
	case word == "code" && containsAny(name, []string{"pin", "backup", "back-up", "back_up", "recovery", "scratch", "emergency"}):
		return Passwords
	case word == "code":
		return Codes | Passwords
	case word == "cvv", word == "cvc":
		return Bank
	case word == "seed", word == "mnemonic":
		return Wallets
	case word == "token" && otp:
		return Codes | Keys
	case otp && (word == "secret" || word == "key"): // as in setupSpans
		return Passwords | Keys
	case word == "cookie", word == "authorization", apiName.MatchString(name): // as in namedSpans
		return Keys
	case walletName.MatchString(name):
		return Wallets
	case word == "token":
		return Keys
	}
	return Keys | Wallets
}

var (
	phraseAtEnd = regexp.MustCompile(`(?:seed[ _-]?(?:phrase|words)|(?:mnemonic|recovery)[ _-]?phrase)$`) // as in namedSpans
	// A keystore_pw is a password.
	passwordAtEnd = regexp.MustCompile(`(?i)(?:^|[_-])(?:p|pw|pas|pasw|psw|pswd|parol|clave|mdp|pin|creds?|credentials?)(?:[_-]?\d{1,2})?$|[a-z](?-i:Pw|Psw|Pswd|Pin|PIN|Creds?|Credentials?)(?:[_-]?\d{1,2})?$`)
	// An sshKey, but not a monkey.
	surelyKey = regexp.MustCompile(`(?i)(?:^|[_-])(?:key|hash)(?:[_-]?\d{1,2})?$|(?-i:[a-z]Key)$`)
)

// canBePassword reports whether a field in the object of a user can hold a
// password by its name. "token" can't, but "monkey" may be the name of the user.
func canBePassword(key string) bool {
	of, end := besideKind(key), nameEnd(key)
	return of&Passwords != 0 ||
		!besideUser.MatchString(end) && !phraseAtEnd.MatchString(lowerCase(end)) && !(maybeBesideUser(key) && (of != Keys|Wallets || surelyKey.MatchString(end)))
}

// shortPassword: a letter, a digit and a sign.
func shortPassword(v string) bool {
	return len(v) == 3 && strings.ContainsFunc(v, isLetter) && strings.ContainsFunc(v, isDigit) && strings.ContainsAny(v, "!@#$%^&*")
}

var (
	percent = regexp.MustCompile(`^[\d.,]+%$`)
	isoDate = regexp.MustCompile(`^\d{4}-\d\d-\d\d(?:T[\d:.]+(?:Z|[+-][\d:]+)?)?$`)
)

// secretLike is for a value in a place where a password is likely, but where a
// name or another word can be, too.
func secretLike(v string) bool {
	return !isoDate.MatchString(v) && isLoginPassword(v, false) || fourDigits.MatchString(v) || randomCase(v) ||
		len(v) >= 4 && strings.ContainsFunc(v, isDigit) && strings.ContainsAny(v, "!@#$%^&*") && !percent.MatchString(v) && !notPassword.MatchString(v) && !oneEmail.MatchString(v) && literal(v)
}

// fieldSpans finds the passwords in the value of a JSON field such as "user" or
// "accounts". suffix is the rest of its name, and its value starts at i.
// judged has the values that an object around this one had, too.
func fieldSpans(text, suffix string, i int, kinds Kinds, judged map[span]bool) []span {
	var found []span
	several := suffix != "" && strings.ContainsAny(suffix[:1], "sS")
	if text[i] == '{' { // {"accounts":{"bob":"...","ann":"..."}}
		if userObject.MatchString(suffix) {
			end := objectEnd(text, i, 1024) // users can be nested, so each of them must not read much
			if end == 0 {
				end = min(len(text), i+1024)
			}
			fields(text, i, end, func(key string, v span, depth int) {
				if judged[v] {
					return
				}
				got := text[v.start:v.end]
				if quoted := text[v.start-1] == '"' || text[v.start-1] == '\''; !several && !quoted { // a mere number can be a balance
					return
				}
				if depth == 1 && strings.Count(got, " ") < 3 && (!recordField.MatchString(nameEnd(key)) || several && nameField.MatchString(key)) {
					judged[v] = true
					// In a list, the key is a name. In {"user":{"token":"..."}} it isn't.
					if secretLike(got) && (several || kinds|IDs == AllKinds || kinds&besideKind(key) != 0 || canBePassword(key)) {
						found = append(found, v)
					}
				}
			})
		}
		return found
	}
	v, _, ok := jsonString(text, i)
	if !ok {
		open, _, quote := quoteAt(text, i)
		if !quote {
			return nil
		}
		v, _ = openString(text, open, min(len(text), open+1024))
	}
	got := text[v.start:v.end]
	if m := pairValue.FindStringSubmatchIndex(got); m != nil { // {"login":"bob:..."}
		p := got[m[2]:m[3]]
		if pairField.MatchString(suffix) && len(p) >= 4 && literal(p) && m[4] == m[5] || !neverAPair.MatchString(suffix) && secretLike(p) {
			found = append(found, span{v.start + m[2], v.start + m[3]})
		}
	}
	if len(found) == 0 && suffix != "" && strings.Trim(suffix, "0123456789_-") == "" && secretLike(got) { // {"user1":"..."}
		found = append(found, v)
	}
	return found
}
