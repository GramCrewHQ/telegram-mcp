package safety

import (
	"encoding/base64"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// This file finds credentials in text. Four kinds of evidence count: a shape
// that only a key has (a prefix, a PEM block, a JWT), a checksum (see wallet.go,
// codes.go and ids.go), a place that holds a credential (a URL, a header) and a
// name next to a value (PASSWORD=...).
// What is ambiguous, such as six digits, needs words around it that say what it
// is. Only 64 hexadecimal digits are hidden unless the words say that they are
// public, see hexKeySpans.
//
// Go's regular expressions take linear time, so no text can stall them.

// span is a byte range to replace.
type span struct{ start, end int }

// redactSecrets replaces every secret of these kinds and returns how many there
// were.
func redactSecrets(s string, kinds Kinds) (string, int) {
	text, at := legible(s)
	found := secretSpans(text, kinds)
	if len(found) == 0 {
		return s, 0
	}
	slices.SortFunc(found, func(a, b span) int { return a.start - b.start })
	merged := found[:1]
	for _, f := range found[1:] {
		if last := &merged[len(merged)-1]; f.start < last.end {
			last.end = max(last.end, f.end)
		} else {
			merged = append(merged, f)
		}
	}
	var b strings.Builder
	done := 0
	for _, f := range merged {
		if at != nil {
			f = span{int(at[f.start]), int(at[f.end])}
		}
		b.WriteString(s[done:f.start])
		b.WriteString(SecretPlaceholder)
		done = f.end
	}
	b.WriteString(s[done:])
	return b.String(), len(merged)
}

// legible undoes what keyboards, autocorrect and invisible characters do to a
// key, keeping its case. at[i] is where byte i of the result comes from in s;
// nil means that both are the same.
func legible(s string) (text string, at []int32) {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }) {
		return s, nil
	}
	b := make([]byte, 0, len(s))
	at = make([]int32, 0, len(s)+1)
	composed := norm.NFC.IsNormalString(s)
	for i := 0; i < len(s); {
		if !composed { // letters whose accents are characters of their own
			n := norm.NFC.NextBoundaryInString(s[i:], true)
			if one := norm.NFC.String(s[i : i+max(n, 0)]); n > 0 && one != s[i:i+n] {
				part, _ := legible(one) // in one piece, so it doesn't come back here
				for k := range len(part) {
					b, at = append(b, part[k]), append(at, int32(i))
				}
				i += n
				continue
			}
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		c := -1 // the ASCII character to use instead
		switch {
		case r < utf8.RuneSelf:
			c = int(r)
		case r == utf8.RuneError:
		case r >= 0xff01 && r <= 0xff5e: // full-width ASCII
			c = int(r - 0xff01 + '!')
		case unicode.Is(unicode.Pd, r) || r == '−':
			c = '-'
		case r >= '٠' && r <= '٩': // digits in Arabic and Persian
			c = int(r - '٠' + '0')
		case r >= '۰' && r <= '۹':
			c = int(r - '۰' + '0')
		case r == 'ı': // for Go, these two are no upper and lower case of i and I
			c = 'i'
		case r == 'İ':
			c = 'I'
		case r == 'ـ': // only makes an Arabic word longer
			i += n
			continue
		default:
			switch f := foldRune(r); f {
			case quote: // the rules only know ' and "
				c = '\''
				if r == '“' || r == '”' {
					c = '"'
				}
			case ' ', '\n':
				c = int(f)
			case -1:
				i += n
				continue
			}
		}
		if c >= 0 {
			b, at = append(b, byte(c)), append(at, int32(i))
		} else {
			for k := range n {
				b, at = append(b, s[i+k]), append(at, int32(i+k))
			}
		}
		i += n
	}
	if string(b) == s {
		return s, nil
	}
	return string(b), append(at, int32(len(s)))
}

// secretSpans finds the secrets of these kinds. What looks like two kinds is
// found by the rules of both, so no kind depends on another one being on.
func secretSpans(text string, kinds Kinds) []span {
	lower := lowerCase(text) // for literals only: offsets can differ
	run := longestRun(text)
	var found []span
	for i := range keyShapes {
		p := &keyShapes[i]
		if kinds&p.kinds == 0 || run < p.run || !containsAny(lower, p.literals) {
			continue
		}
		for m := range p.re.find(text) {
			g := span{m[0], m[1]}
			for i := 2; i < len(m); i += 2 {
				if m[i] >= 0 {
					g = span{m[i], m[i+1]}
				}
			}
			if g.end > g.start && (p.valid == nil || p.valid(text[g.start:g.end])) {
				found = append(found, g)
			}
		}
	}
	if kinds&Keys != 0 {
		found = append(found, headerSpans(text, lower)...)
		found = append(found, sessionSpans(text, lower, run)...)
		found = append(found, cloudKeySpans(text, lower, run)...)
	}
	var named []span
	if kinds&(Keys|Wallets|Passwords) != 0 {
		named = namedSpans(text, kinds)
		found = append(found, named...)
	}
	if kinds&Wallets != 0 {
		if run >= 28 || strings.Contains(text, "[") {
			found = append(found, walletKeySpans(text)...)
		}
		if run >= 64 {
			found = append(found, exceptAPIKeys(text, kinds, hexKeySpans(text))...)
		}
		found = append(found, seedSpans(text)...)
		found = append(found, exceptAPIKeys(text, kinds, contextSpans(text, lower, run))...)
	}
	if kinds&^IDs != 0 { // what is next to a user can be of any other kind
		found = append(found, loginSpans(text, lower, kinds, named)...)
	}
	if kinds&Passwords != 0 {
		found = append(found, passwordSpans(text)...)
	}
	if kinds&(Passwords|Keys|Wallets) != 0 {
		found = append(found, setupSpans(text, kinds)...)
	}
	if kinds&Codes != 0 {
		found = append(found, oneTimeCodeSpans(text)...)
	}
	if kinds&Bank != 0 {
		found = append(found, bankSpans(text)...)
	}
	if kinds&IDs != 0 {
		found = append(found, idSpans(text)...)
	}
	return found
}

var (
	apiName, walletName     = linearly(labelPattern(`(?i)` + keyOfAPI)), linearly(labelPattern(`(?i)` + keyOfWallet))
	apiBefore, walletBefore = linearly(labelPattern(`(?i)` + keyOfAPI + toValue)), linearly(labelPattern(`(?i)` + keyOfWallet + `[ _-]?(?:key|secret)?` + toValue))
)

// toValue is all that may stand between the name of a key and its value.
const toValue = `[\w.-]{0,24}["'` + "`" + `*_\\)\]]{0,4}` + ofMine + `[^\p{L}\d]{0,8}(?:(?:` + told + `)[^\p{L}\d]{0,8})?$`

// ownerOf is the kind of key that the label in front of i names: Keys or
// Wallets, or 0 if it doesn't say.
func ownerOf(text string, i int) Kinds {
	label := text[max(0, i-96):i]
	switch {
	case apiBefore.MatchString(label): // also WALLET_API_KEY
		return Keys
	case walletBefore.MatchString(label):
		return Wallets
	}
	return 0
}

// exceptAPIKeys drops what a label calls the key of an API, if the user wants to
// see those: it may have the form of a wallet key.
func exceptAPIKeys(text string, kinds Kinds, found []span) []span {
	if kinds&Keys != 0 {
		return found
	}
	return slices.DeleteFunc(found, func(f span) bool { return ownerOf(text, f.start) == Keys })
}

// longestRun is the length of the longest string of characters keys are made
// of. Ordinary words are short, which rules most expressions out at once.
func longestRun(text string) int {
	n, longest := 0, 0
	for i := range len(text) {
		if c := text[i]; isDigit(rune(c)) || isLetter(rune(c)) || strings.IndexByte("_-+/=", c) >= 0 {
			n++
			longest = max(longest, n)
		} else {
			n = 0
		}
	}
	return longest
}

func containsAny(s string, literals []string) bool {
	return slices.ContainsFunc(literals, func(l string) bool { return strings.Contains(s, l) })
}

// keyShape finds secrets by their form alone. The group that matched is the
// secret, or the whole match without groups. The expression runs only when the lower-case
// text has one of the literals.
type keyShape struct {
	kinds    Kinds
	run      int // needs a longestRun of this length, too
	literals []string
	re       *linear
	valid    func(string) bool
}

func shape(re string, literals ...string) keyShape {
	return keyShape{kinds: Keys, literals: literals, re: linearly(regexp.MustCompile(re))}
}

func (k keyShape) of(kinds Kinds) keyShape {
	k.kinds = kinds
	return k
}

func (k keyShape) long(run int) keyShape {
	k.run = run
	return k
}

func (k keyShape) when(valid func(string) bool) keyShape {
	k.valid = valid
	return k
}

const pemName = `(?:[A-Z0-9]+[ \t]+)*PRIVATE[ \t]+KEY(?:[ \t]+BLOCK)?[ \t]*-+`

var keyShapes = []keyShape{
	// Private key blocks. Telegram splits long messages, so one can lack its
	// start or its end.
	shape(`(?is)-+[ \t]*BEGIN[ \t]+`+pemName+`.*?(?:-+[ \t]*END[ \t]+`+pemName+`|$)`, "begin"),
	shape(`(?i)(?:[A-Za-z0-9+/=]{16,}(?:\s|\\r|\\n)+)*[A-Za-z0-9+/=]*(?:\s|\\r|\\n)*-+[ \t]*END[ \t]+`+pemName, "end"),
	shape(`(?i)AGE-SECRET-KEY-1[A-Z0-9]{20,}`, "age-secret-key-"),

	// AI services.
	shape(`sk-(?:proj|ant|svcacct|admin|or|None|lf)-[\w-]{10,}`, "sk-"),
	shape(`(?:^|[^A-Za-z0-9])(sk-[A-Za-z0-9]{20,}[\w-]*)`, "sk-"),
	shape(`(?:^|[^A-Za-z0-9])(sk-[\w-]{20,})`, "sk-").when(mixed),
	shape(`(?:gsk_|xai-|pplx-|r8_|hf_|api_org_)[A-Za-z0-9]{20,}`, "gsk_", "xai-", "pplx-", "r8_", "hf_", "api_org_"),
	shape(`AIza[\w-]{30,}|\bAQ\.Ab[\w-]{30,}|GOCSPX-[\w-]{20,}|\bya29\.[\w.-]{20,}|\b1//0[\w-]{30,}`, "aiza", "aq.ab", "gocspx-", "ya29.", "1//0"),

	// Code hosting, packages and cloud platforms.
	shape(`gh[pousr]_[\w.-]{15,}\w|github_pat_\w{20,}`, "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"),
	shape(`gl(?:pat|ptt|cbt|rt|dt|oas|soat|ft|imt|agent)-[\w.-]{15,}\w`, "glpat-", "glptt-", "glcbt-", "glrt-", "gldt-", "gloas-", "glsoat-", "glft-", "glimt-", "glagent-"),
	shape(`(?:^|[^A-Za-z0-9])((?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16,})`, "akia", "asia", "abia", "acca"),
	shape(`npm_[A-Za-z0-9]{20,}|pypi-[\w-]{20,}|dckr_(?:pat|oat)_[\w-]{20,}`, "npm_", "pypi-", "dckr_"),
	shape(`cf(?:ut|at|k)_[\w-]{20,}|\bv1\.0-[0-9a-f]{24}-[0-9a-f]{100,}`, "cfut_", "cfat_", "cfk_", "v1.0-"),
	shape(`do[opr]_v1_[0-9a-f]{32,}|dapi[0-9a-f]{32}|\bhv[sbr]\.[\w-]{20,}|sbp_[0-9a-f]{32,}|sb_secret_[\w-]{16,}|sntry[su]_[\w+/=-]{20,}|gl(?:sa|c)_[\w+/=-]{20,}|tskey-[\w-]{16,}|PMAK-[\w-]{20,}|NRAK-[A-Z0-9]{20,}`,
		"_v1_", "dapi", "hvs.", "hvb.", "hvr.", "sbp_", "sb_secret_", "sntry", "glsa_", "glc_", "tskey-", "pmak-", "nrak-"),

	shape(`(?i)(?:AccountKey|SharedAccessKey)=([\w+/]{20,}={0,2})`, "accountkey=", "sharedaccesskey="),
	shape(`(?:\b|_)dp\.(?:pt|st|ct|sa|scim|audit)\.[\w.-]{40,}|nfp_\w{36,}|pscale_(?:tkn|oauth|pw)_[\w.=-]{32,}|(?:\b|_)pul-[0-9a-f]{40}|rubygems_[0-9a-f]{48}|HRKU-AA[\w-]{58}|(?:\b|_)AKCp\w{60,}|(?:\b|_)aio_[A-Za-z0-9]{28}`,
		"dp.", "nfp_", "pscale_", "pul-", "rubygems_", "hrku-", "akcp", "aio_"),
	shape(`sha256~[\w-]{43}|nvapi-[\w-]{40,}|lsv2_(?:pt|sk)_[\w]{32,}|tvly-[\w-]{20,}|(?:\b|_)fc-[0-9a-f]{32}|(?:\b|_)sk_[0-9a-f]{48}|ops_eyJ[\w=-]{40,}`, "sha256~", "nvapi-", "lsv2_", "tvly-", "fc-", "sk_", "ops_eyj"),
	shape(`(?s)PuTTY-User-Key-File-.*?Private-Lines:[ \t]*\d+\s+(.*?)(?:$|\n[ \t\r>]*\n)`, "putty-user-key-file-"),

	// Payments, chat and other services.
	shape(`figd_[\w-]{20,}|(?:\b|_)pat[A-Za-z0-9]{14}\.[0-9a-f]{64}|pat-(?:na|eu|ap)\d-[0-9a-f-]{36}|tfp_[\w.=-]{40,}|xkeysib-[0-9a-f]{64}-\w{16}|(?:\b|_)[0-9a-f]{32}-us\d{1,2}(?:\b|_)`, "figd_", "pat", "tfp_", "xkeysib-", "-us"),
	shape(`FLWSECK(?:_TEST)?-[\w-]{12,}|EZ[AT]K[A-Za-z0-9]{54}|shippo_(?:live|test)_[0-9a-f]{40}|(?:\b|_)EAAA[\w-]{56,}|access-(?:sandbox|development|production)-[0-9a-f-]{36}`, "flwseck", "ezak", "eztk", "shippo_", "eaaa", "access-"),
	shape(`(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{10,}|whsec_[A-Za-z0-9+/=_-]{16,}`, "k_live_", "k_test_", "whsec_"),
	shape(`creem_\w{16,}`, "creem_").when(mixed),
	shape(`xox[a-z](?:\.xox[a-z])?-[\w-]{10,}|xapp-[\w-]{10,}`, "xox", "xapp-"),
	shape(`hooks\.slack\.com/(?:services|workflows|triggers)/([\w/-]{10,})`, "hooks.slack.com"),
	shape(`(?i)discord(?:app)?\.com/api/(?:v\d+/)?webhooks/\d+/([\w-]{20,})`, "/webhooks/"),
	shape(`\b[MNO][\w-]{22,28}\.[\w-]{6,7}\.[\w-]{27,}`, ".").when(mixed).long(27),
	shape(`(?:^|[^0-9])(\d{8,10}:[\w-]{35,})`, ":").long(35),
	shape(`\b(?:key-|SK)[0-9a-f]{32}\b`, "key-", "sk").long(32),
	shape(`\bLTAI[A-Za-z0-9]{12,}|\bAKID[A-Za-z0-9]{13,}`, "ltai", "akid"),
	shape(`\bSG\.[\w-]{16,}\.[\w-]{16,}|shp(?:at|ca|pa|ss)_[0-9a-fA-F]{32}|sq0(?:atp|csp)-[\w-]{20,}|ATATT3x[\w=-]{20,}|lin_api_[A-Za-z0-9]{20,}|(?:ntn|secret)_[A-Za-z0-9]{40,}`,
		"sg.", "shp", "sq0", "atatt3x", "lin_api_", "ntn_", "secret_"),

	// Logins in URLs. A database password is often not percent-encoded, so it
	// reaches to the last @. Other URLs can have an @ in their path.
	shape(`(?i)(?:postgres(?:ql)?|mysql|mariadb|mongodb|rediss?|amqps?|clickhouse|mssql|sqlserver|nats)(?:\+\w+)?://[^\s:/]*:(\S+)@`, "://"),
	shape(`(?i)[a-z][a-z0-9+.-]*://[^\s:/@?#]*:([^\s/@?#]+)@`, "://"),
	shape(`[\w.-]+:([^\s/:]+)@(?:\d{1,3}(?:\.\d{1,3}){3}|[\w.-]+:\d{2,5})\b`, "@"),
	shape(`(?i)tg://login\?token=([\w%=-]+)`, "tg://login"),
	shape(`(?i)[?&](?:key|code|auth|sig|signature|x-amz-signature|x-amz-security-token|x-goog-signature)=([\w%.~+/=-]{16,})`, "?", "&").when(func(v string) bool {
		return mixed(v) && (strings.ContainsFunc(v, isUpper) && strings.ContainsFunc(v, isLower) || strings.Trim(v, "0123456789abcdef") == "")
	}),

	shape(`eyJ[\w-]{8,}(?:\.[\w-]*){2,4}`, "eyj"),
	shape(`(?i)(?:\b|_)bearer\s+["'`+"`"+`]?([\w.~+/=-]{16,})`, "bearer").when(func(v string) bool { return random(v, 16) }),
	shape(`(?i)(?:\b|_)basic\s+([A-Za-z0-9+/]{8,}={0,2})`, "basic").when(func(v string) bool {
		raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(v, "="))
		return err == nil && strings.Contains(string(raw), ":")
	}),
	shape(`(?i)(?:^|\s)--(?:[a-z]+-)*(?:password|passwd|passphrase)[ \t]+([^\s-]\S*)`, "--").when(literal).of(Passwords),
	shape(`(?i)(?:^|\s)--(?:[a-z]+-)*(?:token|secret|api-?key|access-key|secret-key|private-key)[ \t]+([^\s-]\S*)`, "--").when(literal),
	shape(`(?i)<[\w.:-]*(?:password|passwd)(?:\s[^<>]*)?>([^<\s][^<]*)</`, "</").when(literal).of(Passwords),
	shape(`(?i)<[\w.:-]*(?:secret|token|api-?key|private-?key)(?:\s[^<>]*)?>([^<\s][^<]*)</`, "</").when(literal),
	shape(`(?:\b|_)sshpass[ \t]+-p[ \t]*(\S+)|(?:\b|_)mysql(?:dump|admin)?[ \t][^\n]*?-p([^\s-]\S*)`, "sshpass", "mysql").when(literal).of(Passwords),
	shape(`(?i)(?:\b|_)curl\b[^\n]*?\s(?:-u|--user)[ \t]*["']?[^\s:"']+:(\S+)`, "curl").when(literal).of(Passwords),
	shape(`WIFI:(?:(?:\\.|[^;\\\n])*;)*?P:((?:\\.|[^;\\\n])+)`, "wifi:").of(Passwords),
	shape(`WIFI:(?:(?:\\+[^\\\n]|[^;\\\n])*;)*?P:((?:\\+[^\\\n]|[^;\\\n])+)`, "wifi:").of(Passwords), // in a string of JSON
	shape(`(?i)otpauth://\S*?[?&]secret=([a-z2-7]+)`, "otpauth:").of(Passwords),

	// Wallet keys with a prefix. The ones that prove themselves are in wallet.go.
	shape(`(?:suiprivkey|nsec|ncryptsec)1[02-9ac-hj-np-z]{50,}|(?:SUIPRIVKEY|NSEC|NCRYPTSEC)1[02-9AC-HJ-NP-Z]{50,}|(?:\w+_x?sk|(?:\b|_)xprv)1[02-9ac-hj-np-z]{50,}`, "suiprivkey1", "nsec1", "ncryptsec1", "sk1", "xprv1").of(Wallets),
	shape(`PVT_(?:K1|R1|WA)_[1-9A-HJ-NP-Za-km-z]{40,}|(?:\b|_)(?:edsk|spsk|p2sk)[1-9A-HJ-NP-Za-km-z]{50,}`, "pvt_", "edsk", "spsk", "p2sk").of(Wallets),
	// A wallet file. Its password may be weak.
	shape(`(?i)"ciphertext\\{0,3}"\s*:\s*\\{0,3}"([0-9a-f]{32,})`, "ciphertext").of(Wallets),
	shape(`(?i)"ciphertext\\{0,3}"[^\x00]*?"mac\\{0,3}"\s*:\s*\\{0,3}"([0-9a-f]{64})`, "ciphertext").of(Wallets),
}

// mixed: a digit next to letters, which hyphenated words rarely have, and not
// only as a year or a counter at the end.
func mixed(v string) bool {
	body := strings.TrimRight(v, "0123456789")
	return strings.ContainsFunc(body, isDigit) && strings.ContainsFunc(body, isLetter)
}

func isDigit(r rune) bool  { return r >= '0' && r <= '9' }
func isLetter(r rune) bool { return r|0x20 >= 'a' && r|0x20 <= 'z' }
func isUpper(r rune) bool  { return r >= 'A' && r <= 'Z' }
func isLower(r rune) bool  { return r >= 'a' && r <= 'z' }

// head is enough of a value to judge it by, however long it is.
func head(v string) string { return v[:min(len(v), 256)] }

// random: at least n characters that look generated rather than written.
func random(v string, n int) bool {
	if len(v) < n || strings.Contains(v, "://") {
		return false
	}
	digit, letter := strings.ContainsFunc(v, isDigit), strings.ContainsFunc(v, isLetter)
	word := !strings.ContainsFunc(v, func(r rune) bool { return !isDigit(r) && !isLetter(r) })
	return digit && letter || word && len(v) >= max(n, 16)
}

var (
	// variable is a reference to a value kept elsewhere.
	variable = regexp.MustCompile(`^(?:\$\{?[A-Z_][A-Z0-9_]*\}?|\$\{.*|\$\(.*|\{\{.*|<[^<>]*>?|%[A-Z_]+%|process\.env\b.*|os\.(?:environ|getenv)\b.*|\[redacted.*|\[filtered.*)[;,"'` + "`" + `)]*$`)
	masked   = regexp.MustCompile(`^[*•●xX.…_#-]+$`)
	// reference is code that stays code without spaces around: a call on an
	// object, or a field that is named like the credential itself.
	reference = regexp.MustCompile(`(?i)^[A-Z_]\w*(?:\??\.[A-Z_]\w*)+(?:\(.*\)[\s,;)}]*$|(?:\.|_)?(?:password|passwd|secret|token|key)[;,)}]*(?:\s|$))`)
	// expression is code that computes the value: getPassword(), req.body.token
	expression = regexp.MustCompile(`^(?:await\b.*|new\b.*|[A-Za-z_]\w*(?:\??\.[A-Za-z_]\w*)*\(.*|[A-Za-z_]\w*(?:\??\.[A-Za-z_]\w*)+[;,)]*)$`)
	// notValues follow the name of a credential without being one.
	notValues = regexp.MustCompile(`(?i)^(?:true|false|null|nil|none|undefined|empty|string|str|text|number|int|bool|boolean|any|object|bytes?|varchar|required|optional|yes|no|n/?a|ok|unknown|missing|invalid|incorrect|wrong|correct|expired|changed|updated|reset|forgotten|forgot|hidden|protected|secret|password|1password|token|please|same|link|here|sent|below|above|see|at|the|is|not|must|should|and|or|\d+-(?:digit|char|character|letter|bit|byte)s?|(?:base\d+\w*|sha-?\d+|md5)-[a-z]+)$`)
	// address is a public blockchain address, which people call a token.
	address = regexp.MustCompile(`^(?:0x[0-9a-fA-F]{40}|T[1-9A-HJ-NP-Za-km-z]{33}|[EUk]Q[\w-]{46}|[1-9A-HJ-NP-Za-km-z]{32,44})$`)
)

var (
	ticker      = regexp.MustCompile(`^[A-Z]{2,6}$`)
	sureAddress = regexp.MustCompile(`^(?:0x[0-9a-fA-F]{40}|T[1-9A-HJ-NP-Za-km-z]{33}|[EUk]Q[\w-]{46})$`)
)

// literal reports whether v can be a credential at all.
func literal(v string) bool {
	v = head(v)
	v = strings.Trim(v, `"'`+"`"+`\`)
	return v != "" && !variable.MatchString(v) && !masked.MatchString(v)
}

// What an authorization can be besides a login.
var granted = regexp.MustCompile(`(?i)^(?:granted|denied|allowed|pending|enabled|disabled|active|inactive|failed|success(?:ful)?|basic|bearer)$`)

var headerName = linearly(regexp.MustCompile(`(?i)(?:\b|_)(?:authorization|(?:set-)?cookie)\b(?:["'\\]{0,4}[ \t]*[:=][ \t]*["'\\]{0,4}|["'][ \t]*,[ \t]*["'])(?:(bearer|basic|token|bot|digest|api-?key|negotiate|ntlm|hmac|aws4-hmac-sha256)[ \t]+)?`))

// lowerCase makes letters the same that are for (?i). strings.ToLower alone
// leaves the long s and a few old Cyrillic letters as they are.
func lowerCase(s string) string {
	s = strings.ToLower(s)
	if !strings.ContainsFunc(s, func(r rune) bool { return lowerRune(r) != r }) {
		return s
	}
	return strings.Map(lowerRune, s)
}

func lowerRune(r rune) rune {
	if r < 0x80 && !isUpper(r) || r >= 0x2e80 && r < 0xa640 {
		return r
	}
	return unicode.ToLower(unicode.ToUpper(r))
}

// headerSpans finds the value of HTTP headers that carry a login.
func headerSpans(text, lower string) []span {
	if !containsAny(lower, []string{"authorization", "cookie"}) {
		return nil
	}
	var found []span
	e := ends{text: text}
	taken := 0 // everything before is part of a value
	for m := range headerName.find(text) {
		if m[1] < taken {
			continue
		}
		limit := 0 // where the string of JSON ends that has the value
		if quote := m[1] - 1; m[2] < 0 && strings.IndexByte("\"'", text[quote]) >= 0 || m[2] >= 0 && strings.IndexByte("\"'", text[m[2]-1]) >= 0 {
			if m[2] >= 0 {
				quote = m[2] - 1
			}
			for text[quote-1] == '\\' {
				quote--
			}
			if s, _, ok := jsonString(text, quote); ok && atStringEnd(text, s.end) {
				limit = s.end
			}
		}
		v, closed := span{m[1], e.wordEnd(m[1])}, &e.wordClosed
		scheme := ""
		if m[2] >= 0 {
			scheme = strings.ToLower(text[m[2]:m[3]])
		}
		cookie := strings.Contains(strings.ToLower(text[m[0]:m[1]]), "cookie")
		if cookie || scheme == "digest" || strings.HasPrefix(scheme, "aws4") { // a list of values
			v.end, closed = e.lineEnd(v.start), &e.lineClosed
		}
		// Keep what closes a quoted header.
		if limit > v.start && limit < v.end {
			v.end = limit
		} else {
			v.end = max(v.start, e.withoutClosing(closed, v.end))
		}
		got := head(text[v.start:v.end])
		switch {
		case !literal(got),
			cookie && !strings.Contains(got, "="),
			limit == 0 && !cookie && scheme == "" && !random(got, 16),
			limit > 0 && !cookie && scheme == "" && (notValues.MatchString(got) || granted.MatchString(got)): // in JSON, the name is enough
			continue
		}
		taken = v.end
		found = append(found, v)
	}
	return found
}

// credentialName matches the name of a credential, the rest of a longer name
// and what stands between it and the value. The value is read separately: a
// rejected one can hold the name of the next.
var credentialName = linearly(labelPattern(`(?i)(?:` +
	`(passwords?|passwd|passphrase|passcode|passwort|pwd|pass|\bpw\b|密码|密碼|口令|пароль|パスワード|비밀번호|` + passwordNames + `)` +
	`|(seed[ _-]?(?:phrase|words)|mnemonic(?:[ _-]?phrase)?|(?:secret[ _-]?)?recovery[ _-]?phrase|助记词|助記詞)` +
	`|((?:api|access|secret|private|auth|client|bot|webhook|encryption|signing|master|session|refresh|service|deploy|consumer|shared|license|bearer)[ _-]?(?:(?:secret|private)[ _-]?key|key|token|secret|hash)|` + walletKeyNames + `|` + privateKeyNames + `|` + apiKeyNames + `|` + keyNames + `|secret)` +
	`|(token|[_-]key|\b[as]k\b)` +
	`)([\w.-]*)(["'` + "`" + `*_\\)\]]{0,4})` + ofMine +
	`(?:([ \t]*)(=>|:=|=|:)[ \t]*` + // assigned
	`|([ \t]*(?:` + told + `)[ \t]*:?[ \t]*)` + // told
	`|\s*)`)) // or just next to each other

// told stands between a name and its value in a sentence. A value can begin with
// the same letters, see isGlued. \x{e0} is à, which labelPattern doesn't make an
// "a" of: "la" needs its boundaries.
const told = `\b(?:is|was|are|to|es|est|ist|lautet|adalah|ialah|la)\b(?:[ \t]+(?:now|still)\b)?|l\x{e0}|é|это|هو|هي|[ \t]-[ \t]|->|是|为|為|改成|改为|改為|设为|設為|设置为|は|が|는|은`

var dayAtStart = regexp.MustCompile(`^\d{4}[-/.]\d{1,2}[-/.]\d{1,2}(?:[^\x21-\x7e]|$)`)

// Names that contain one of the words above but hold something else.
var (
	// Before "token" and "key" only: CACHE_PASSWORD is a password.
	harmlessPrefix = regexp.MustCompile(`(?i)(?:^|[_.-])(?:max|min|num|next|page|prev|total|public|pub|primary|foreign|sort|partition|cache|idempotency)[_-]?$`)
	harmlessSuffix = regexp.MustCompile(`(?i)(?:^|[_.-])(?:count|limit|type|url|uri|id|ids|name|expir\w*|ttl|length|len|size|max|min|policy|file|path|dir|manager|address|symbol|hint|field|label|format|version|algorithm|used|usage|enabled|required|placeholder|timeout|interval|duration|retries|attempts|days|hours|minutes|seconds|price|cost|supply|amount|balance|decimals|rate)$`)
	camelHump      = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

type credentialKind int

const (
	password credentialKind = iota + 1
	seedPhrase
	strong
	weak // "token" and "..._key" mean many other things
)

// namedSpans finds values that follow the name of a credential.
func namedSpans(text string, kinds Kinds) []span {
	var found []span
	e := ends{text: text}
	taken := 0 // everything before is part of a value
	for m := range credentialName.find(text) {
		if m[1] < taken {
			continue
		}
		kind := credentialKind(0)
		for k := password; k <= weak; k++ {
			if m[2*k] >= 0 {
				kind = k
			}
		}
		if kind == password && strings.HasSuffix(strings.ToLower(text[m[2]:m[3]]), " api") { // "mã truy cập API"
			kind = strong
			m[2*strong], m[2*strong+1] = m[2], m[3]
		}
		start, end := m[2*kind], m[2*kind+1]
		word, suffix := text[start:end], text[m[10]:m[11]]
		for start > 0 && isNameByte(text[start-1]) {
			start--
		}
		prefix := text[start:m[2*kind]]
		told := m[18] >= 0
		separate := !told && m[16] < 0
		from := m[1] // where the value starts
		switch plural := strings.EqualFold(suffix, "s"); {
		case word[len(word)-1] >= utf8.RuneSelf && suffix != "": // no space after a Chinese name
			from, suffix, told, separate = m[10], "", false, true
			m[16] = -1
		case separate && from == m[13]: // nothing in between
			continue
		case plural && kind == weak && word != strings.ToUpper(word), !plural && continues(word, suffix):
			continue
		case !strings.EqualFold(prefix+word+suffix, "secret_id") && harmlessSuffix.MatchString(camelHump.ReplaceAllString(suffix, "${1}_${2}")):
			continue
		case kind == weak && harmlessPrefix.MatchString(camelHump.ReplaceAllString(prefix, "${1}_${2}")):
			continue
		}
		if told && strings.ContainsAny(text[m[18]:m[19]], "はが는은") && dayAtStart.MatchString(text[from:]) {
			continue // the day on which the password was changed
		}
		if from == m[1] && m[16] < 0 && isGlued(text, from) { // no "is", but the start of "is-land2026"
			for from > m[13] && !isSpace(text[from-1]) {
				from--
			}
			told = told && strings.TrimSpace(text[m[18]:max(m[18], from)]) != ""
			separate = !told
		}
		name := prefix + word + suffix
		shouting := strings.ContainsFunc(name, isUpper) && !strings.ContainsFunc(name, isLower)
		assigned := m[16] >= 0 && text[m[16]:m[17]] != ":"
		if strings.EqualFold(word, "pass") && (told || separate || prefix != "" && isLetter(rune(prefix[len(prefix)-1])) && !(shouting && assigned)) {
			continue // a season pass, bypass, compass
		}
		if told && kind != password && strings.HasPrefix(strings.ToLower(strings.TrimSpace(text[m[18]:m[19]])), "to") {
			continue // the access key to the building
		}
		// A name written by a program, not in a sentence.
		quoted := strings.ContainsAny(text[m[12]:m[13]], `"'`)
		identifier := quoted || shouting || strings.Contains(name, "_") || camelCase(name) || strings.HasPrefix(strings.ToLower(name), "x-")
		if kind == weak && (shouting && (assigned || prefix != "") || identifier && prefix != "" && strings.EqualFold(word, "token")) {
			kind = strong
		}

		of := Keys
		switch {
		case kind == password:
			of = Passwords
		case kind == seedPhrase:
			of = Wallets
		case apiName.MatchString(name):
		case walletName.MatchString(name):
			of = Wallets
		case aboutKeys.MatchString(name): // a private key may open either
			of |= Wallets
		}
		if kinds&of == 0 {
			continue
		}

		v, quotes := e.valueAt(from)
		if v.start == v.end && m[16] >= 0 && !assigned { // on the next line, like after a heading
			next := v.start + len(text[v.start:]) - len(strings.TrimLeft(text[v.start:], " \t\r\n"))
			if v = (span{next, e.wordEnd(next)}); !e.blankBehind(v.end) || !e.passwordLike(v) || strings.HasSuffix(text[v.start:v.end], ":") {
				continue
			}
			identifier = false
		}
		// In a URL the value ends with its parameter.
		inURL, inString := start > 0 && (text[start-1] == '?' || text[start-1] == '&'), false // of JSON
		if inURL {
			v.end = min(v.end, e.parameterEnd(v.start))
		}
		if inURL || !quotes && !quoted && m[16] >= 0 {
			if end := jsonEnd(text, span{v.start, min(v.end, v.start+512)}); end >= 0 {
				v.end, inString = end, true
			}
		}
		if !quotes && !inURL && !inString && m[16] >= 0 {
			v.end = e.bareEnd(v, quoted, start > 0 && strings.IndexByte("{,", text[start-1]) >= 0)
		}
		if kind == seedPhrase && !quotes && m[16] >= 0 && identifier {
			v.end = e.lineEnd(v.start)
		}
		got := text[v.start:v.end]
		core := strings.TrimRight(strings.Trim(head(got), `"'`+"`"+`\`), ".,;:!?)}]\"'`\\")
		if !literal(got) || core == "" || got == "{}" && !quotes || notValues.MatchString(core) && (!inURL || len(got) == len(core)) {
			continue
		}
		if !quotes && !inURL && !inString && m[16] >= 0 && !shouting && isVariable(name, got, e.blankBehind(v.end)) {
			continue
		}
		line := head(text[v.start:e.lineEnd(v.start)])
		if !quotes && reference.MatchString(line) {
			continue
		}
		spaced := m[14] >= 0 && m[15] > m[14]
		ok := false
		switch {
		case kind == weak:
			n := 16
			if quoted {
				n = 8
			}
			if inString { // the name is enough, unless it is a coin: token=USDT
				ok = len(core) >= 4 && !ticker.MatchString(core) && !sureAddress.MatchString(core)
			} else {
				ok = random(core, n) && !address.MatchString(core) || quoted && !quotes && fourDigits.MatchString(core)
			}
		case kind == seedPhrase:
			ok = m[16] >= 0 && (identifier || quotes) // sentences: see contextSpans
		case separate:
			ok = kind == password && passwordLike(core) || random(core, 16) && mixed(core)
		case told:
			ok = kind == password && passwordLike(core) || random(core, 8)
		case assigned:
			ok = quotes || !(spaced && expression.MatchString(line))
		case identifier:
			ok = !(quotes && strings.Contains(core, " ") && !strings.ContainsFunc(core, isDigit)) // a label
		case kind == password:
			ok = passwordLike(core) || (inString || e.blankBehind(v.end)) && len(core) >= 4 && core[0] < utf8.RuneSelf ||
				len(core) >= 4 && strings.ContainsFunc(core, isLetter) && strings.ContainsAny(core, notInWords)
		default:
			ok = random(core, 6) || inString && secretLike(core)
		}
		if ok {
			taken = v.end
			found = append(found, v)
		}
	}
	return found
}

// bareEnd is where a value without quotes ends in JSON: a number, true, false or
// an object. Without quotes, a name must be a field: {secret:false,lang:"en"}.
func (e *ends) bareEnd(v span, quoted, inObject bool) int {
	text := e.text
	got := head(text[v.start:v.end])
	if m := bareValue.FindStringSubmatchIndex(got); m != nil && (quoted || m[2] >= 0 && inObject) {
		return v.start + max(m[3], m[5])
	}
	if quoted && strings.HasPrefix(got, "{") {
		end := objectEnd(text, v.start, objectSize)
		if end == 0 { // cut off, or long
			line, _, _ := strings.Cut(text[v.start:min(len(text), v.start+objectSize)], "\n")
			end = max(v.end, v.start+len(strings.ToValidUTF8(line, "")))
		}
		if end > 0 && (end <= v.end || e.valueInside(v.start, end)) {
			return end
		}
	}
	return v.end
}

// valueInside is the field of an object that has the secret itself. Others, such
// as a schema, stay from the first space on.
var valueInside = regexp.MustCompile(`(?i)["'](?:value|raw|plain(?:text)?|text|secret|content|current|new|old|default|data)\\{0,3}["']\s*:\s*(?:\\{0,3}["']|\d)`)

var (
	variableName = regexp.MustCompile(`^(?:[a-z]+(?:[A-Z][a-z]+)+|[a-z]+(?:_[a-z]+)+)[,;)]*$`)
	ofCredential = regexp.MustCompile(`(?:^|_)(?:password|passwd|passphrase|passcode|pwd|pass|secret|token|key)(?:_|$)`)
	// Words that people don't put into a password, but programmers into a name.
	ofProgram = regexp.MustCompile(`(?:^|_)(?:hash|hashed|digest|encrypted|encoded|input|field|value|param|parameter|arg|ref|column|schema|validator|placeholder)(?:_|$)`)
)

// isVariable reports code that hands on a variable: "password: passwordHash". A
// name without such a word must end a line of code, since "password: myPassword"
// may be one that somebody chose.
func isVariable(name, v string, lineEnds bool) bool {
	if name == "" || !isLower(rune(name[0])) || len(v) > 64 || !variableName.MatchString(v) {
		return false
	}
	words := strings.ToLower(camelHump.ReplaceAllString(strings.TrimRight(v, ",;)"), "${1}_${2}"))
	return ofCredential.MatchString(words) && (ofProgram.MatchString(words) || lineEnds && strings.ContainsAny(v[len(v)-1:], ",;"))
}

const notInWords = "0123456789!@#$%^&*+=~|"

func passwordLike(v string) bool {
	return len(v) >= 6 && !strings.Contains(v, "://") && strings.ContainsAny(v, notInWords)
}

// isGlued reports that the word in front of i, such as "is", goes on behind it,
// so it is a part of the value.
func isGlued(text string, i int) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:i])
	behind, _ := utf8.DecodeRuneInString(text[i:])
	return before < 0x2e80 && !strings.ContainsRune(" \t\r\n:=>,،(\"'`*", before) && i < len(text) && !unicode.IsSpace(behind) && !strings.ContainsRune("\"'`", behind)
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

func isNameByte(c byte) bool {
	return c == '_' || c == '-' || c == '.' || isDigit(rune(c)) || isLetter(rune(c))
}

// continues reports whether suffix only makes word longer, as in secretary or
// tokenizer, instead of starting another part of the name.
func continues(word, suffix string) bool {
	if suffix == "" {
		return false
	}
	last, next := rune(word[len(word)-1]), rune(suffix[0])
	return isLower(next) || isUpper(next) && isUpper(last)
}

func camelCase(s string) bool {
	for i := 1; i < len(s); i++ {
		if isLower(rune(s[i-1])) && isUpper(rune(s[i])) {
			return true
		}
	}
	return false
}

// valueAt returns the value that starts at i: what is between its quotes, or
// everything up to white space or a Chinese, Japanese or Korean character.
func (e *ends) valueAt(i int) (v span, quoted bool) {
	text := e.text
	if strings.HasPrefix(text[i:], "[") { // a list
		if n := strings.IndexByte(text[i:min(e.lineEnd(i), i+1024)], ']'); n > 0 {
			return span{i + 1, i + n}, false
		}
	}
	if open, escapes, ok := quoteAt(text, i); ok {
		end, closed := e.closing(open, escapes)
		if closed {
			return span{open + 1, end - escapes}, true
		}
		if end > open+1 {
			return span{open + 1, end}, true // never closed: it may have spaces
		}
	}
	return span{i, e.wordEnd(i)}, false
}

// quoted is a string whose quotes were looked for.
type quoted struct {
	span
	closed bool
}

// closing returns where the quote is that ends the string which opens at open
// behind so many backslashes, or the end of its line if nothing closes it.
func (e *ends) closing(open, escapes int) (end int, closed bool) {
	text := e.text
	last := &e.strings[strings.IndexByte("\"'`", text[open])][escapes]
	apostrophe := func(k int) bool { // it's, but don't read a long line for each name in it
		return text[k] == '\'' && k-open < 256 && inWord(text, k)
	}
	// A quote inside the last string didn't close it, so what does is the same.
	if last.start <= open && open < last.end && !(last.closed && apostrophe(last.end)) {
		return last.end, last.closed
	}
	*last = quoted{span{open, e.lineEnd(open)}, false}
	n := 0 // the backslashes in front of k
	for k := open + 1; k < last.end; k++ {
		switch {
		case text[k] == '\\':
			n++
			continue
		case apostrophe(k):
		case text[k] == text[open] && closes(n, escapes):
			last.end, last.closed = k, true
		}
		n = 0
	}
	return last.end, last.closed
}

// inWord reports a letter or digit on both sides of i, except for Chinese,
// Japanese and Korean, which have no spaces.
func inWord(text string, i int) bool {
	in := func(r rune) bool { return r < 0x2e80 && (unicode.IsLetter(r) || unicode.IsDigit(r)) }
	before, _ := utf8.DecodeLastRuneInString(text[:i])
	behind, _ := utf8.DecodeRuneInString(text[i+1:])
	return in(before) && in(behind)
}

// ends finds where words, lines and other parts end. It remembers the last
// answer, because many names in front of one long word, or of a line with a long
// end, would otherwise read it again and again.
type ends struct {
	text                   string
	word, line             span
	parameter, blank       span
	wordClosed, lineClosed span         // the quotes and brackets at the end of a word and a line
	signs                  span         // the word of passwordLike
	lastURL, lastSign      int          // where the last :// and the last sign are in it
	strings                [3][4]quoted // for each kind of quote, and how many backslashes are in front
	insideFrom             int
	inside                 span // the first valueInside behind insideFrom
}

func (e *ends) wordEnd(i int) int {
	return e.find(&e.word, i, func(r rune) bool { return unicode.IsSpace(r) || r >= 0x2e80 && r != utf8.RuneError })
}

func (e *ends) lineEnd(i int) int {
	return e.find(&e.line, i, func(r rune) bool { return r == '\n' })
}

// parameterEnd is where a parameter of a URL ends, if its word doesn't before.
func (e *ends) parameterEnd(i int) int {
	return e.find(&e.parameter, i, func(r rune) bool { return r == '&' || r == '#' })
}

// blankBehind reports that the rest of the line is white space.
func (e *ends) blankBehind(i int) bool {
	return e.find(&e.blank, i, func(r rune) bool { return !unicode.IsSpace(r) }) >= e.lineEnd(i)
}

// withoutClosing is where the quotes and brackets in front of end begin. last is
// for ends of one kind, since words and lines take turns.
func (e *ends) withoutClosing(last *span, end int) int {
	if last.end != end {
		i := end
		for i > 0 && strings.IndexByte("\"'`\\,}])", e.text[i-1]) >= 0 {
			i--
		}
		*last = span{i, end}
	}
	return last.start
}

// valueInside reports a match of the expression between i and end. One that
// starts later ends later, too, so the first one is enough.
func (e *ends) valueInside(i, end int) bool {
	if e.inside.end == 0 || i < e.insideFrom || i > e.inside.start {
		e.insideFrom, e.inside = i, span{len(e.text), len(e.text) + 1} // none
		if m := valueInside.FindStringIndex(e.text[i:]); m != nil {
			e.inside = span{i + m[0], i + m[1]}
		}
	}
	return e.inside.end <= end
}

// passwordLike is passwordLike(text[v.start:v.end]) for many v with the same end.
func (e *ends) passwordLike(v span) bool {
	if e.signs.end != v.end || v.start < e.signs.start {
		word := e.text[v.start:v.end]
		e.signs, e.lastURL, e.lastSign = v, v.start+strings.LastIndex(word, "://"), v.start+strings.LastIndexAny(word, notInWords)
		if e.lastURL < v.start {
			e.lastURL = -1
		}
		if e.lastSign < v.start {
			e.lastSign = -1
		}
	}
	return v.end-v.start >= 6 && e.lastURL < v.start && e.lastSign >= v.start
}

func (e *ends) find(last *span, i int, stop func(rune) bool) int {
	if i < last.start || i > last.end || last.end == 0 {
		n := strings.IndexFunc(e.text[i:], stop)
		if n < 0 {
			n = len(e.text) - i
		}
		*last = span{i, i + n}
	}
	return last.end
}

// Words that say what an otherwise ordinary string is.
var (
	// Not the first line of a PEM block, which is no wallet.
	aboutKeys   = linearly(labelPattern(`(?i)(?:priv(?:ate)?|secret|wallet)[\s_-]{0,3}keys?(?:[^\w-]|_|-[^-]|$)|\bpk\b|` + walletKeyNames + `|` + privateKeyNames + `|приватн|\bwif\b|(?:\b|_)keypair`))
	aboutSeeds  = linearly(labelPattern(`(?i)` + seedNames + `|seed[ _-]?(?:phrase|words?|key)|\bseed(?:\s*[:=]|\s+is\b)|mnemonic|recovery[ _-]?(?:phrase|words)|secret[ _-]?phrase|助记词|助記詞|恢复词|мнемон|сид[ -]?фраз`))
	longHex     = regexp.MustCompile(`(?:0[xX])?[0-9a-fA-F]{64,}`)
	longBase58  = regexp.MustCompile(`[1-9A-HJ-NP-Za-km-z]{51,}`)
	byteArray   = regexp.MustCompile(`\[(?:\s*\d{1,3}\s*,){31,}\s*\d{1,3}\s*,?\s*\]`)
	hashLabel   = regexp.MustCompile(`(?i)(?:tx|txn|txid|tx_?hash|hash|commit|sha-?\d*|digest|checksum|block|transaction|signature|sig|public[ _-]?key|pub[ _-]?key|address|交易|哈希|签名|公钥|地址)["')\]]*(?:[\s:=#(/"']|\bis\b|是|为)*$`)
	wordList    = regexp.MustCompile(`(?:\d{1,2}[.):]?[ \t]*)?\p{Latin}{3,9}(?:[\s,;.*•|/-]+(?:\d{1,2}[.):]?\s*)?\p{Latin}{3,9}){11,}`)
	word        = regexp.MustCompile(`\p{Latin}+`)
	cloudToken  = regexp.MustCompile(`[\w-]{37,}`)
	cloudSecret = regexp.MustCompile(`[A-Za-z0-9/+]{40,}`)
)

// fillers lists common words that are in no BIP-39 list of seed words, of any
// language with Latin letters.
var fillers = map[string]bool{
	"the": true, "and": true, "for": true, "your": true, "with": true, "are": true, "not": true, "from": true, "our": true, "was": true,
	"has": true, "its": true, "but": true, "also": true, "please": true, "them": true, "been": true, "could": true, "which": true, "where": true,
	"que": true, "los": true, "las": true, "por": true, "con": true, "para": true, "del": true, "como": true, "más": true, "les": true, "des": true, "une": true, "est": true, "pour": true, "dans": true, "qui": true, "pas": true, "avec": true, "não": true, "uma": true, "com": true, "der": true, "die": true, "das": true, "und": true, "ist": true, "nicht": true, "per": true, "che": true, "non": true, "della": true,
}

// contextSpans finds wallet keys and seed phrases that are secret only because
// of the words around them.
func contextSpans(text, lower string, run int) []span {
	var found []span
	if (run >= 51 || strings.Contains(text, "[")) && aboutKeys.MatchString(text) {
		for _, re := range []*regexp.Regexp{longBase58, byteArray} {
			for _, m := range re.FindAllStringIndex(text, -1) {
				if !hashLabel.MatchString(text[max(0, m[0]-32):m[0]]) {
					found = append(found, span{m[0], m[1]})
				}
			}
		}
	}
	if aboutSeeds.MatchString(text) {
		for _, w := range wordList.FindAllStringIndex(text, -1) {
			// Prose has words that no seed phrase can contain. They end a phrase.
			run, n := span{w[0], w[0]}, 0
			for _, m := range word.FindAllStringIndex(text[w[0]:w[1]], -1) {
				if start, end := w[0]+m[0], w[0]+m[1]; !fillers[strings.ToLower(text[start:end])] {
					if n++; n == 1 {
						run.start = start
					}
					run.end = end
					continue
				}
				if n >= 12 {
					found = append(found, run)
				}
				n = 0
			}
			if n >= 12 {
				found = append(found, run)
			}
		}
	}
	return found
}

// cloudKeySpans finds cloud keys without a prefix.
func cloudKeySpans(text, lower string, run int) []span {
	var found []span
	exact := func(re *regexp.Regexp, ok func(string) bool) {
		for _, m := range re.FindAllStringIndex(text, -1) {
			if ok(text[m[0]:m[1]]) {
				found = append(found, span{m[0], m[1]})
			}
		}
	}
	generated := func(v string) bool {
		return len(v) == 40 && strings.ContainsFunc(v, isDigit) && strings.ContainsFunc(v, isUpper) && strings.ContainsFunc(v, isLower)
	}
	if run >= 37 && strings.Contains(lower, "cloudflare") {
		exact(cloudToken, func(v string) bool {
			return generated(v) || len(v) == 37 && strings.Trim(v, "0123456789abcdef") == ""
		})
	}
	if run >= 40 && containsAny(lower, []string{"akia", "asia", "aws"}) {
		exact(cloudSecret, generated)
	}
	return found
}
