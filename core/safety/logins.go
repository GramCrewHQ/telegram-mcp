package safety

import (
	"encoding/base64"
	"encoding/binary"
	"regexp"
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
	setupLabel = labelPattern(`(?i)(?:` + setupNames + `|(?:\b|_)(?:setup|set-up|secret|entry|authenticator|2fa|two-factor|totp|otp|mfa|security)[ _-]*(?:setup[ _-]*|secret[ _-]*)?(?:key|secret|code)|(?:\b|_)(?:totp|2fa|authenticator)(?:\b|_)|设置密钥|設定金鑰|(?:两步|二步|双重|两步骤|安全)?(?:验证|驗證)?(?:密钥|密鑰|金鑰)|ключ(?:\s+(?:настройки|безопасности))?|clave(?: de configuración| secreta)?|chave(?: de configuração| secreta)?|clé(?: de configuration| secrète)?|einrichtungsschlüssel|セットアップ\s?キー|설정\s?키)` +
		whose + gives + verb + `?` + gives + setupKey)
	// "TOTP secret:", but not "2FA code" or "2FA will ..."
	sureSetup     = regexp.MustCompile(`(?i)(?:totp|otp|2fa|mfa|two|authenticator|步).*(?:key|secret|钥|鑰).*[:=]\s*$`)
	unspoken      = regexp.MustCompile(`(?:^|[ -])[^aeiouy -]+(?:[ -]|$)`)
	anyKey        = regexp.MustCompile(`(?i)secret|` + keyNames)
	setupLiterals = append(orPlainAll("kunci", "khóa", "khoá", "anahtar", "مفتاح", "totp", "2fa", "authenticator", "key", "secret", "code", "密钥", "密鑰", "金鑰", "ключ", "clave", "chave", "clé:", "clé de c", "clé sec", "schlüssel", "キー", "키"), "clé")

	loginPair    = regexp.MustCompile(email + `(?:[:;|]|[ \t]+[/|][ \t]*|[ \t]*[/|][ \t]+|[ \t]+:[ \t]+)(\S{1,256})`)
	loginLabeled = regexp.MustCompile(`(?i)(?:` + notInWord + `(?:login|log-in|user(?:name)?|account|acct|e-?mail|usuario|usuário|compte|konto|benutzer)|账号|帐号|賬號|帳號|账户|用户名|邮箱|логин|почта|アカウント|계정)[ \t]*[:=]?[ \t]*[^\s/|:;,]+[ \t]*[:/|][ \t]*(\S{1,256})`)

	signInLink = regexp.MustCompile(`(?i)https?://[^\s<>"]*?(?:magic|log-?in|sign-?in|reset|invit|verif|confirm|activat)[^\s<>"]*`)
	linkToken  = regexp.MustCompile(`(?:[\w-]|%[0-9A-Fa-f]{2}){16,}`)
	escaped    = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	publicPart = regexp.MustCompile(`/(?:commits?|tree|blob|tx|block)/$`)
	uuid       = regexp.MustCompile(`^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
)

// setupSpans finds setup keys for two-step verification. They are passwords, but
// "API 密钥" and "钱包密钥" name keys of the same form, and a mere "secret" is
// one of an API as well.
func setupSpans(text, lower string, kinds Kinds) []span {
	if !containsAny(lower, setupLiterals) {
		return nil
	}
	var found []span
	for _, m := range setupLabel.FindAllStringSubmatchIndex(text, -1) {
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

func loginSpans(text, lower string) []span {
	var found []span
	for _, re := range []*regexp.Regexp{loginPair, loginLabeled} {
		if re == loginPair && !strings.Contains(text, "@") || !strings.ContainsAny(text, ":;/|") {
			continue
		}
		for at := 0; ; {
			m := re.FindStringSubmatchIndex(text[at:])
			if m == nil {
				break
			}
			v := span{at + m[2], at + m[3]}
			tight := re == loginPair && strings.HasSuffix(text[:v.start], ":") && text[v.start-2] != ' '
			whole := text[v.start:v.end]
			// "Summer,2026" is one password, but in "Tulip4821,500" it ends before.
			for _, after := range []*regexp.Regexp{afterPassword, afterWord} {
				v.end = v.start + after.FindStringIndex(whole)[0]
				if isLoginPassword(text[v.start:v.end], tight) {
					found = append(found, v)
					break
				}
				if isAmount(strings.TrimLeft(text[v.end:], ",;. )")) { // behind a name
					break
				}
			}
			at = v.end // the next login may follow without a space
		}
	}
	if strings.Contains(lower, "http") {
		for _, m := range signInLink.FindAllStringIndex(text, -1) {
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
)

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
