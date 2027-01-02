package safety

import (
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"regexp"
	"regexp/syntax"
	"strings"
)

// This file finds what signs in to an account without being a key of a service:
// Telegram sessions, setup keys for two-step verification, a name with its
// password, and links that sign in.

var (
	sessionToken = regexp.MustCompile(`[\w+/-]{200,}={0,2}`)
	aboutSession = regexp.MustCompile(`(?i)(?:string|telegram|telethon|pyrogram|gramjs)[ _-]?session|session[ _-]?string|telethon|pyrogram|gramjs|会话串|會話串|строк\p{L}* сессии|cadena de sesión`)
)

// sessionSpans finds the strings in which Telegram libraries keep a login. Who
// has one is signed in to the account.
func sessionSpans(text, lower string, run int) []span {
	if run < 200 {
		return nil
	}
	var found []span
	about := strings.Contains(lower, "ession") && aboutSession.MatchString(text) || strings.Contains(lower, "gram") && aboutSession.MatchString(text) || containsAny(lower, []string{"会话", "會話", "telethon", "сессии", "sesión"}) && aboutSession.MatchString(text)
	for _, m := range sessionToken.FindAllStringIndex(text, -1) {
		v := text[m[0]:m[1]]
		if about || isSession(v) {
			found = append(found, span{m[0], m[1]})
		}
	}
	return found
}

// isSession recognizes what Telethon, GramJS and Pyrogram write, in either
// alphabet of Base64: the number of the data center, its address and port or some
// settings, and a key of 256 bytes.
func isSession(v string) bool {
	if len(v) < 340 || len(v) > 440 {
		return false
	}
	v = strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(v), "=")
	// Maybe with the version of Telethon and GramJS, or in _italics_.
	for _, body := range []string{v, strings.TrimPrefix(v, "1"), strings.Trim(v, "_"), strings.TrimPrefix(strings.Trim(v, "_"), "1")} {
		b, err := base64.RawURLEncoding.DecodeString(body)
		if err != nil || len(b) < 263 || b[0] < 1 || b[0] > 5 {
			continue
		}
		n := len(b)
		port := binary.BigEndian.Uint16(b[n-258:])
		address := n == 1+4+2+256 || n == 1+16+2+256 || int(binary.BigEndian.Uint16(b[1:])) == n-1-2-2-256
		if address && (port == 443 || port == 80 || port == 5222) {
			return true
		}
		if last := b[n-1]; last <= 1 && ((n == 263 || n == 267) && b[1] <= 1 || n == 271 && b[5] <= 1) {
			return true
		}
	}
	return false
}

const (
	// A name without spaces, and a sign between it and the password.
	email = `[\w.+-]{1,64}@[\w-]{1,63}(?:\.[\w-]{1,63}){1,4}`
	// Base32, as people copy it: in groups, in capitals or not.
	setupKey = `((?-i:(?:[A-Z2-7]{4,8}[ -]){1,15}[A-Z2-7]{1,8}|(?:[a-z2-7]{4,8}[ -]){1,15}[a-z2-7]{1,8}|[A-Z2-7]{16,64}|[a-z2-7]{16,64}))`
)

var (
	setupLabel = linearly(labelPattern(`(?i)(?:` + setupNames + `|(?:\b|_)(?:setup|set-up|secret|entry|authenticator|2fa|two-factor|totp|otp|mfa|security)[ _-]*(?:setup[ _-]*|secret[ _-]*)?(?:key|secret|code)|(?:\b|_)(?:totp|2fa|authenticator)(?:\b|_)|设置密钥|設定金鑰|(?:两步|二步|双重|两步骤|安全)?(?:验证|驗證)?(?:密钥|密鑰|金鑰)|ключ(?:\s+(?:настройки|безопасности))?|clave(?: de configuración| secreta)?|chave(?: de configuração| secreta)?|clé(?: de configuration| secrète)?|einrichtungsschlüssel|セットアップ\s?キー|설정\s?키)` +
		whose + gives + verb + `?` + gives + setupKey))
	// "TOTP secret:", but not "2FA code" or "2FA will ..."
	sureSetup = regexp.MustCompile(`(?i)(?:totp|otp|2fa|mfa|two|authenticator|步).*(?:key|secret|钥|鑰).*[:=]\s*$`)
	unspoken  = regexp.MustCompile(`(?:^|[ -])[^aeiouy -]+(?:[ -]|$)`)
	anyKey    = regexp.MustCompile(`(?i)secret|` + keyNames)

	loginPair    = linearly(regexp.MustCompile(email + `(?:[:;|]|[ \t]+[/|][ \t]*|[ \t]*[/|][ \t]+|[ \t]+:[ \t]+)(\S{1,256})`))
	loginName    = `(?i)(?:` + notInWord + `(?:login|log-in|user(?:name)?|account|acct|e-?mail|usuario|usuário|compte|konto|benutzer)|账号|帐号|賬號|帳號|账户|用户名|邮箱|логин|почта|アカウント|계정)[ \t]*[:=]?[ \t]*` // in front of it
	loginStart   = linearly(regexp.MustCompile(loginName))
	loginLabeled = linearly(regexp.MustCompile(loginName + `([^\s/|:;,]+)[ \t]*[:/|][ \t]*(\S{1,256})`))

	signInLink = linearly(regexp.MustCompile(`(?i)https?://[^\s<>"]*?(?:magic|log-?in|sign-?in|reset|invit|verif|confirm|activat)[^\s<>"]*`))
	linkToken  = regexp.MustCompile(`(?:[\w-]|%[0-9A-Fa-f]{2}){16,}`)
	escaped    = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	publicPart = regexp.MustCompile(`/(?:commits?|tree|blob|tx|block)/$`)
	uuid       = regexp.MustCompile(`^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
)

// setupSpans finds setup keys for two-step verification. They are passwords, but
// "API 密钥" and "钱包密钥" name keys of the same form, and a mere "secret" is
// one of an API as well.
func setupSpans(text string, kinds Kinds) []span {
	var found []span
	for m := range setupLabel.find(text) {
		v := span{withLinked(text, m[2]), m[3]}
		n := setupKeyLen(text[v.start:v.end], sureSetup.MatchString(text[m[0]:v.start]))
		if n == 0 || isAlnumAt(text, v.start+n) {
			continue
		}
		of := ownerOf(text, v.start)
		if of == 0 {
			label := text[m[0]:v.start]
			if of = Passwords; anyKey.MatchString(label) {
				of |= Keys
			}
			if aboutKeys.MatchString(label) { // see namedSpans
				of |= Wallets
			}
		}
		if kinds&of != 0 {
			found = append(found, span{v.start, v.start + n})
		}
	}
	return found
}

// loginSpans finds passwords next to a name, links that sign in, and what JSON
// has next to a user, which can be of other kinds. So it reads the same without
// Passwords and only leaves those out. named has the spans of namedSpans.
func loginSpans(text, lower string, kinds Kinds, named []span) []span {
	var found []span
	passwords := kinds&Passwords != 0
	hidden := map[int]bool{} // where a value starts that has a name of its own
	for _, v := range named {
		hidden[v.start] = true
	}
	var seen marks // for besideSpans
	judged := map[span]bool{}
	object := func(suffix string, value int) { // of a field of JSON
		if passwords {
			found = append(found, fieldSpans(text, suffix, value, kinds, judged)...)
		}
		if seen == nil {
			seen = make(marks, len(text))
		}
		found = append(found, besideSpans(text, value, kinds, seen)...)
	}
	for _, re := range []*linear{loginPair, loginLabeled} {
		if re == loginPair && !(passwords && strings.Contains(text, "@")) || !strings.ContainsAny(text, ":;/|") {
			continue
		}
		r := re.read(text)
		for at := 0; ; {
			next := 0 // where to go on, if not behind the value
			m := r.nextIn(at)
			if m == nil {
				break
			}
			v := span{m[len(m)-2], m[len(m)-1]}
			if re == loginLabeled {
				name, end := m[2], m[3]
				if f := fieldOf.FindStringSubmatchIndex(text[name:min(len(text), v.start+8)]); f != nil {
					object(text[name:name+f[3]], v.start)
					at = v.start // the next field may be a login, too
					continue
				}
				if objectBehind.MatchString(text[name:min(len(text), name+16)]) { // INFO login {"user":...
					object("", name)
					if at = name; end-name <= 256 {
						continue
					}
					// Each login in a long name would read it again. They all have the
					// value behind it, so find them here, and look at the value anyway.
					key := strings.TrimRight(text[name:end], `\"'`)
					last := name + len(strings.TrimRightFunc(key, func(r rune) bool { return syntax.IsWordChar(r) || r == '.' || r == '-' })) // where the name of a field begins
					starts := loginStart.read(text[name:end])
					for k := starts.nextIn(0); k != nil; k = starts.nextIn(k[1]) {
						i := name + k[1]
						if objectBehind.MatchString(text[i:min(len(text), i+16)]) {
							object("", i)
						} else if i >= last { // also for the logins behind it
							if f := fieldOf.FindStringSubmatchIndex(text[i:min(len(text), v.start+8)]); f != nil {
								object(text[i:i+f[3]], v.start)
							}
							break
						}
					}
					starts.done()
					next = v.start
				}
			}
			tight := re == loginPair && strings.HasSuffix(text[:v.start], ":") && text[v.start-2] != ' '
			if n := len(namedValue.FindString(text[v.start:v.end])); n > 0 && !tight && hidden[unquoted(text, v.start+n)] {
				at = cmp.Or(next, v.start+n)
				continue
			}
			var inJSON bool
			word := v.end
			v.end, inJSON = ownPart(text, v, hidden)
			if got := text[v.start:v.end]; passwords && v.end < word && !inJSON && !isLoginPassword(got, tight) && (tight && got != "" || secretLike(got)) { // abc|API_KEY=...
				found = append(found, v)
			}
			whole := text[v.start:v.end]
			// "Summer,2026" is one password, but in "Tulip4821,500" it ends before.
			for _, after := range []*regexp.Regexp{afterPassword, afterWord} {
				v.end = v.start + after.FindStringIndex(whole)[0]
				if got := text[v.start:v.end]; isLoginPassword(got, tight) || inJSON && (secretLike(got) || secretLike(firstColumn(got))) {
					if passwords {
						found = append(found, v)
					}
					break
				}
				if isAmount(strings.TrimLeft(text[v.end:], ",;. )")) { // behind a name
					break
				}
			}
			at = cmp.Or(next, v.end) // the next login may follow without a space
		}
		r.done()
	}
	if passwords && strings.Contains(lower, "http") {
		for m := range signInLink.find(text) {
			for _, t := range linkToken.FindAllStringIndex(text[m[0]:m[1]], -1) {
				if !publicPart.MatchString(text[max(m[0], m[0]+t[0]-10):m[0]+t[0]]) && isLinkToken(escaped.ReplaceAllString(text[m[0]+t[0]:m[0]+t[1]], "")) {
					found = append(found, span{m[0] + t[0], m[0] + t[1]})
				}
			}
		}
	}
	return found
}

var (
	onlyDigits = regexp.MustCompile(`^\d{6,}[\W_]*$`)
	oneEmail   = regexp.MustCompile(`^` + email + `[.,;:)]*$`)
	// What follows a password without a space: a list, or Chinese.
	afterPassword = regexp.MustCompile(`[,;.)]*(?:[,;](?:\d[\d.,]*(?:$|[^\x21-\x7e])|` + email + `)|[\x{2e80}-\x{ffef}]|$)`)
	afterWord     = regexp.MustCompile(`[,;.)]*(?:[,;]` + email + `|[\x{2e80}-\x{ffef}]|$)`)

	// namedValue is a variable in the place of a password: | API_KEY=... Only what
	// is behind the sign can be secret.
	namedValue = regexp.MustCompile(`^` + variableWith)
	nextColumn = regexp.MustCompile(`[,;.)]*[|;,]` + variableWith)
)

// ownPart is where the word v ends at the latest: with its string of JSON, or in
// front of a column with a name whose value is hidden on its own.
func ownPart(text string, v span, hidden map[int]bool) (end int, inJSON bool) {
	end = v.end
	if n := jsonEnd(text, v); n >= 0 {
		end, inJSON = n, true
	}
	if m := nextColumn.FindStringIndex(text[v.start:end]); m != nil {
		if hidden[unquoted(text, v.start+m[1])] {
			return v.start + m[0], inJSON
		}
	}
	return end, inJSON
}

// firstColumn is what other columns follow: Tulip4821;name:a;mail:ann@example.com
func firstColumn(v string) string {
	if i := strings.IndexAny(v, ",;|"); i >= 0 {
		return v[:i]
	}
	return v
}

// unquoted is where the value starts behind its quotes.
func unquoted(text string, i int) int {
	for end := min(len(text), i+8); i < end && strings.IndexByte("\"'`\\", text[i]) >= 0; {
		i++
	}
	return i
}

// variableWith is the name of a variable in capitals or for a credential.
const variableWith = `(?:[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+|(?i:\w*(?:password|passwd|secret|token|api_?key|private_?key)\w*))=`

var notPassword = regexp.MustCompile(`^[/\[<(]|/|://|\.[A-Za-z]{2,4}$|^[+$€£¥]?[\d.,:-]+$|^\[`)

// isLoginPassword: letters with a digit or a sign, and no path, file, date,
// amount or second address. Only right behind an address and a colon can it be
// digits, because elsewhere that is a phone number.
func isLoginPassword(v string, tight bool) bool {
	v = head(v)
	if tight && onlyDigits.MatchString(v) {
		return true
	}
	if tight && strings.ContainsAny(v, "!@#$%^&*") && v[0] != '/' { // no path has those
		v = strings.ReplaceAll(v, "/", "")
	}
	return passwordLike(v) && strings.ContainsFunc(v, isLetter) && !oneEmail.MatchString(v) && !notPassword.MatchString(v) && literal(v)
}

// setupKeyLen returns how much of v is a key, or 0. Words can follow it, which
// are not as long as its groups. Small letters without digits can be words
// altogether, unless the label is sure or one of four groups can't be spoken.
func setupKeyLen(v string, sure bool) int {
	groups := strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == '-' })
	n, letters := 0, 0
	for n < len(groups) && len(groups[n]) == len(groups[0]) {
		letters += len(groups[n])
		n++
	}
	if n < len(groups) {
		switch all := letters + len(groups[n]); all {
		case 16, 26, 32, 52: // usual lengths
			letters = all
			n++
		}
	}
	end := letters + n - 1
	switch digits := strings.ContainsAny(v[:end], "234567"); {
	case letters >= 13 && (digits || v[:end] == strings.ToUpper(v[:end]) || sure || n >= 4 && unspoken.MatchString(v[:end])):
		return end
	case letters < 13 && len(v)-len(groups)+1 >= 13 && strings.ContainsAny(v, "234567"): // in no order
		return len(v)
	}
	return 0
}

// isLinkToken reports a part of a URL that was generated: a UUID, or letters and
// digits without words.
func isLinkToken(v string) bool {
	if uuid.MatchString(strings.Trim(v, "-_")) {
		return true
	}
	longest := 0
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == '-' || r == '_' }) {
		if mixed(part) || randomCase(part) {
			longest = max(longest, len(part))
		}
	}
	return longest >= 16 || len(v) >= 24 && longest >= 8 && strings.ContainsFunc(v, isUpper) && strings.ContainsFunc(v, isLower)
}

// randomCase: capitals in the middle of everything, more than camelCase has.
func randomCase(v string) bool {
	changes := 0
	for i := 1; i < len(v); i++ {
		if isUpper(rune(v[i])) != isUpper(rune(v[i-1])) {
			changes++
		}
	}
	return len(v) >= 16 && changes*4 >= len(v)
}
