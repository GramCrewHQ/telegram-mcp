package safety

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file finds short numbers and codes: bank cards with their expiry date
// and CVV, PINs, backup codes and codes that are used once. A card number proves itself by its prefix,
// length and check digit. The others are only digits, so a label must say what
// they are.

func bankSpans(text, lower string) []span {
	found := ibanSpans(text)
	if cards := cardSpans(text, found); len(cards) > 0 {
		found = append(found, cards...)
		found = append(found, cardDetails(text, cards)...)
	}
	if containsAny(lower, cvvLiterals) {
		for _, v := range valueSpans(text, cvv, nil) {
			if text[v.start-1] == '2' { // CVV2123 is CVV2 and 123, or CVV and 2123
				v.start--
			}
			found = append(found, v)
		}
	}
	return append(found, accountSpans(text, lower)...)
}

func passwordSpans(text, lower string) []span {
	found := loginSpans(text, lower)
	if containsAny(lower, pinLiterals) {
		found = append(found, valueSpans(text, pin, isPIN)...)
	}
	if containsAny(lower, pinFirstLiterals) {
		found = append(found, valueSpans(text, pinFirst, func(text string, m []int) bool {
			label := text[m[3]:m[1]]
			if pin := pinAtEnd.FindStringIndex(label); pin != nil && otherPin.MatchString(label[:pin[0]]) {
				return false
			}
			// In India, a PIN code of six digits is a postcode.
			return m[3]-m[2] != 6 || !postcodeEnd.MatchString(label)
		})...)
	}
	if containsAny(lower, backupLiterals) {
		found = append(found, backupCodeSpans(text)...)
	}
	return found
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// gives stands between a label and its value.
const gives = "(?:[\\s\"'`*_()\\[\\]<>|,#:=-]|是|为|為|は|が|는|은|→){0,8}"

// whose is what a label can say before its value: "PIN (ATM)", "PIN for the
// door is".
const whose = `(?:[ \t]*\([^()\n]{1,20}\))?` + ofMine + `(?:[ \t]+(?:(?:for|of|on|de|del|do|da|für|der|от|для|pour|di|untuk|dari|của|cho|trên|من|لـ|في|على)[ \t]+|d')[^\s:=]+(?:[ \t]+[^\s:=]+){0,4}?(?:[ \t]*[:=]|[ \t]+` + verb + `)|(?:di|untuk|dari|cho|trên|من|في|على)[ \t]+[^\s:=]+(?:[ \t]+[^\s:=]+)?(?:[ \t]*[:=]|[ \t]+` + verb + `))?`

const verb = `(?:(?:is|was|are|es|est|ist|lautet|é|это|adalah|ialah|là|la|هو|هي)(?:[ \t]+(?:now|still))?)`

var linked = regexp.MustCompile(`(?i)(?:^|[^\p{L}\d])(` + verb + `)$`)

// withLinked moves the start of a value of letters and digits to the front of a
// word such as "is" without a space behind it: "IS123456".
func withLinked(text string, start int) int {
	from := max(0, start-24)
	if m := linked.FindStringSubmatchIndex(text[from:start]); m != nil {
		word := text[from+m[2] : start]
		return start - len(word) + strings.LastIndexAny(word, " \t") + 1 // only the "now" of "is now"
	}
	return start
}

// valueSpans finds the last group of re, unless more digits follow.
func valueSpans(text string, re *linear, valid func(text string, m []int) bool) []span {
	var found []span
	for m := range re.find(text) {
		v := span{m[len(m)-2], m[len(m)-1]}
		if v.start < 0 || v.end < len(text) && isDigit(rune(text[v.end])) || valid != nil && !valid(text, m) {
			continue
		}
		found = append(found, v)
	}
	return found
}

// cardBrands has the prefixes and lengths of card numbers. One in ten numbers
// passes the check digit by chance, so lengths that are hardly in use are left
// out: 13 digits for Visa, and less than 16 for Maestro.
var cardBrands = []struct {
	from, to string // the first digits
	min, max int    // how many digits
}{
	{"4", "4", 16, 16}, {"4", "4", 19, 19}, // Visa
	{"51", "55", 16, 16}, {"2221", "2720", 16, 16}, // Mastercard
	{"34", "34", 15, 15}, {"37", "37", 15, 15}, // American Express
	{"6011", "6011", 16, 19}, {"644", "659", 16, 19}, // Discover, RuPay
	{"300", "305", 14, 14}, {"309", "309", 14, 14}, {"36", "36", 14, 14}, {"38", "39", 14, 14}, // Diners Club
	{"3528", "3589", 16, 19},                   // JCB
	{"62", "62", 16, 19}, {"81", "81", 16, 19}, // UnionPay
	{"2200", "2204", 16, 19},                                           // Mir
	{"60", "60", 16, 16}, {"508", "508", 16, 16}, {"82", "82", 16, 16}, // RuPay
	{"9792", "9792", 16, 16},                                                                               // Troy
	{"5018", "5018", 16, 19}, {"5020", "5020", 16, 19}, {"5038", "5038", 16, 19}, {"5893", "5893", 16, 19}, // Maestro
	{"6304", "6304", 16, 19}, {"6759", "6759", 16, 19}, {"6761", "6763", 16, 19},
}

func isCard(digits []byte) bool {
	sum := 0 // Luhn
	for i := range digits {
		d := int(digits[len(digits)-1-i] - '0')
		if i%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	if sum%10 != 0 {
		return false
	}
	for _, b := range cardBrands {
		if p := string(digits[:len(b.from)]); len(digits) >= b.min && len(digits) <= b.max && p >= b.from && p <= b.to {
			return true
		}
	}
	return false
}

// cardLayouts is how people group the digits.
var cardLayouts = [][]int{{4, 4, 4, 4, 3}, {4, 4, 4, 4, 2}, {4, 4, 4, 4, 1}, {4, 4, 4, 4}, {4, 6, 5}, {4, 6, 4}, {6, 13}, {6, 10}, {8, 8}}

// otherNumber is a label of a long number that is not a card.
var otherNumber = linearly(labelPattern(`(?i)(?:(?:\b|_)(?:orders?|invoice|tracking|shipment|parcel|waybill|awb|ticket|booking|reservation|reference|ref|transaction|txn?|receipt|serial|phone|tel|mobile|imei|iccid|sku|isbn|barcode|ean|user|chat|u?id|promo|postal|coupon|discount|voucher|gift|referral|invite|invitation|zip|area|country|error|qr|pedido|commande|bestellung|sendung)|订单|訂單|单号|單號|运单|運單|快递|流水|编号|編號|发票|發票|优惠|優惠|折扣|邀请|邀請|промо|заказ\p{L}*|трек\p{L}*|накладн\p{L}*|注文|주문|송장|` + otherNumberNames + `)` +
	`(?:'s\b)?(?:[\s_-]*(?:numbers?|num|no|nr|id|code|号码?|號碼?|番号|번호|номер|№|nº))?(?:\s+(?:is|was))?[\s"'.:=#№_()是为為-]*$`))

// cardWord near the number means that it pays for the order.
var cardWord = regexp.MustCompile(`(?i)(?:\b|_)(?:card|visa|mastercard|amex)|卡号|卡號|карт`)

// before is what stands in front of i, enough to find a label in it.
func before(text string, i int) string { return text[max(0, i-48):i] }

// cardSpans finds card numbers, but not in the IBANs.
func cardSpans(text string, ibans []span) []span {
	var groups []span // of digits
	total := 0
	for i := 0; i < len(text); i++ {
		start := i
		for i < len(text) && isDigit(rune(text[i])) {
			i++
		}
		for len(ibans) > 0 && ibans[0].end <= start {
			ibans = ibans[1:]
		}
		if i > start && (len(ibans) == 0 || start < ibans[0].start) {
			groups = append(groups, span{start, i})
			total += i - start
		}
	}
	if total < 14 {
		return nil
	}
	// joined: group i goes on after a space, a dash or the like.
	joined := func(i int) bool {
		if i < 1 || i >= len(groups) {
			return false
		}
		gap := text[groups[i-1].end:groups[i].start]
		return len(gap) <= 3 && strings.Trim(gap, " \t") == "" || len(gap) <= 3 && len(strings.Trim(gap, " ")) == 1 && strings.Trim(gap, " -._/") == ""
	}
	var found []span
	digits := make([]byte, 0, 19)
	for i := 0; i < len(groups); i++ {
		g := groups[i]
		if n := g.end - g.start; n >= 14 && n <= 19 {
			if isCard(append(digits, text[g.start:g.end]...)) && !partOfNumber(text, g) && (!otherNumber.MatchString(before(text, g.start)) || cardWord.MatchString(before(text, g.start)) || cardFollows.MatchString(text[g.end:min(len(text), g.end+40)])) {
				found = append(found, g)
			}
			continue
		}
	layouts:
		for _, layout := range cardLayouts {
			d := digits
			for k, n := range layout {
				if i+k >= len(groups) || groups[i+k].end-groups[i+k].start != n || k > 0 && !joined(i+k) {
					continue layouts
				}
				d = append(d, text[groups[i+k].start:groups[i+k].end]...)
			}
			last := i + len(layout) - 1
			inside := i > 0 && joined(i) && joined(last+1) && groups[i-1].end-groups[i-1].start == 4 && (len(found) == 0 || found[len(found)-1].end != groups[i-1].end)
			if isCard(d) && !inside { // a longer number, as on a parcel
				i += len(layout) - 1
				found = append(found, span{g.start, groups[i].end})
				break
			}
		}
	}
	return found
}

// partOfNumber reports digits that belong to a decimal, an amount, a phone
// number or a hexadecimal string.
func partOfNumber(text string, g span) bool {
	if g.start >= 1 && strings.IndexByte("+$", text[g.start-1]) >= 0 || strings.HasSuffix(text[:g.start], "0x") || decimal.MatchString(before(text, g.start)) {
		return true
	}
	hex := 0 // the letter that ends "card" and the one that begins "exp" are fine
	for i := g.start - 1; i >= max(0, g.start-4) && isHex(text[i]); i-- {
		hex++
	}
	for i := g.end; i < min(len(text), g.end+4) && isHex(text[i]); i++ {
		hex++
	}
	return hex > 3
}

// decimal: 0.4242, but not the 1. of a list.
var decimal = regexp.MustCompile(`(?:^|\D)0\.$|\d{3}\.$`)

func isHex(c byte) bool { return isDigit(rune(c)) || c|0x20 >= 'a' && c|0x20 <= 'f' }

const (
	month = `(?:1[0-2]|0?[1-9])`
	year  = `(?:20)?[2-4]\d`
	// The expiry date in every form that needs no label.
	date = month + `[ \t]?[/|-][ \t]?` + year + `|20[2-4]\d[/|-]` + month
	sep  = `(?:[\s|,;:/()-]|、){1,4}` // between the fields of a card
)

// Next to a card number, less is needed to recognise the rest of the card.
var (
	// 12/29, 12|2029 or 2029-12, unless it is part of a date.
	expiry = linearly(regexp.MustCompile(`(?:^|[^\d/-])(` + date + `)`))
	// exp 1229, expires Dec 2029, 有效期 2029年12月, "exp_month": 12
	expiryLabeled = linearly(regexp.MustCompile(`(?i)(?:(?:\b|[\d_])exp(?:iry|iration|ires?)?(?:[^\p{L}\d\n][^\d\n]{0,15}?)?|(?:\b(?:valid|good)[ \t]*(?:thru|through|until|till|to)|\b(?:vence|validade|vencimiento|gültig)|有效期|到期|срок|действ|有効期限|유효기간)[^\d\n]{0,16}?)` +
		`((?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*[\s.,/'-]{0,3}` + year + `|20[2-4]\d[\s/.年-]{1,3}` + month + `月?|` + month + `[\s/|.月年-]{0,3}` + year + `年?|(?:20)?[2-4]\d|` + month + `)`))
	// Another date in the same message.
	otherDate = linearly(regexp.MustCompile(`(?i)(?:deliver\p{L}*|ship\p{L}*|arriv\p{L}*|due|meet\p{L}*|\bon|\bby|\bbefore|\bfrom|\bat|доставк\p{L}*|发货|送达|交货|会议)[\s:]*$`))
	// The expiry date right after the number, in any form.
	afterCard = regexp.MustCompile(`^` + sep + `((?:` + month + `[\s|,;:/.-]{1,3}|0[1-9]|1[0-2])` + year + `|20[2-4]\d[\s|,;:/.-]{1,3}` + month + `)(?:\D|$)`)
	// Three or four digits after the number: at the end of a line, or with the
	// expiry date behind them. An amount has a currency.
	cvvAfterCard = regexp.MustCompile(`^` + sep + `(\d{3,4})(?:[ \t]*(?:$|[\n|,;"'` + "`" + `*_)\]}>])|[ \t]+` + month + `[ \t]?[/|-])`)
	// After the expiry date, any will do.
	cvvAfterExpiry = regexp.MustCompile(`^` + sep + `(\d{3,4})(?:\D|$)`)
	cvvAlone       = linearly(regexp.MustCompile(`(?m)^[ \t]*(\d{3,4})[ \t]*$`))
	// A "code" is the CVV only if no other word says what it is for.
	cvvOfCard = linearly(regexp.MustCompile(`(?im)(?:\bcid|\bcsc|\bpin|\bsecurity[ _-]?code|\bcódigo de (?:seguridad|segurança)|\bcode de sécurité|код\s+безопасности|(?:^|[\d,;|.])[ \t]*(?:code|código|код))` + gives + verb + `?` + gives + `(\d{3,4})`))
	// What makes a number a card, whatever it is called.
	cardFollows = regexp.MustCompile(`(?i)^[\s|,;:/-]{0,4}(?:` + month + `[ \t]?[/|-][ \t]?` + year + sep + `\d{3,4}(?:\D|$)|exp(?:iry|iration|ires)?(?:[^\p{L}]|$)|cv[vc]|valid[ \t]*thru|有效期)`)
)

// cardDetails finds the expiry date and the CVV of the cards in text.
func cardDetails(text string, cards []span) []span {
	var found []span
	for _, re := range []*linear{cvvAlone, cvvOfCard} {
		found = append(found, valueSpans(text, re, nil)...)
	}
	dates := append(valueSpans(text, expiryLabeled, nil), valueSpans(text, expiry, func(text string, m []int) bool {
		return !otherDate.MatchString(before(text, m[2]))
	})...)
	at := func(re *regexp.Regexp, i int) (span, bool) {
		// The expressions read a few characters. They need not see the rest.
		if m := re.FindStringSubmatchIndex(text[i:min(len(text), i+32)]); m != nil {
			return span{i + m[2], i + m[3]}, true
		}
		return span{}, false
	}
	for _, c := range cards {
		if v, ok := at(afterCard, c.end); ok {
			dates = append(dates, v)
		} else if v, ok := at(cvvAfterCard, c.end); ok {
			found = append(found, v)
		}
	}
	dates = slices.DeleteFunc(dates, func(d span) bool { return fullDate.MatchString(text[d.end:min(len(text), d.end+6)]) })
	for _, d := range dates {
		if v, ok := at(cvvAfterExpiry, d.end); ok {
			found = append(found, v)
		}
	}
	return append(found, dates...)
}

// fullDate is the rest of 12/29/2026 or 2026-12-31.
var fullDate = regexp.MustCompile(`^[/-](?:\d\d|20\d\d)(?:[^\d]|$)`)

// notInWord stands before a label that must not be the end of another word.
// Chinese and Japanese have no spaces, so their letters may precede it.
const notInWord = `(?:^|[^\p{Latin}\p{Cyrillic}])`

var (
	cvv = linearly(labelPattern(`(?i)(?:` + notInWord + `(?:cvv2?|cvc2?|cvn2?)(?:\s?[/|]\s?(?:cvv2?|cvc2?|cvn2?))?(?:[\s_-]?(?:code|number|no\.?|码|碼))?|安全码|安全碼|セキュリティコード|보안\s?코드|security[ _-]?code|código de (?:seguridad|segurança)|code de sécurité|card verification (?:code|number|value)|` + cvvNames + `)` +
		whose + gives + verb + `?` + gives + `(\d{3,4})`))
	cvvLiterals = orPlainAll("keamanan", "mã bảo mật", "mã an toàn", "güvenlik", "أمان", "امان", "prüfnummer", "безопасности", "cvv", "cvc", "cvn", "安全码", "安全碼", "セキュリティ", "보안", "security", "seguran", "segurid", "sécurité", "card ver")

	// Groups: words before the label, the label, "code", words after it, what
	// stands before the value, the value.
	pin = linearly(labelPattern(`(?i)(?:` + notInWord + `|_)(pin(?:'(?:im|in|iniz|imiz)|ku|mu)?|пин|暗証|핀|` + pinNames + `)([\s_-]{0,2}(?:code|number|no\.?|码|碼|код\p{L}*|番号|コード|번호|nummer|kod(?:unuz|um|u)?|numara\p{L}*)|code|码|碼)?` +
		`(` + whose + `)(` + gives + `(?:(?:` + verb + `|to|->)` + gives + `)?)(\d{4,8})`))
	pinLiterals = []string{"mã truy", "ma truy", "pin", "пин", "暗証", "핀", "السري", "التعريف"}

	// A pin on a map or a board, or of a chip.
	otherPin = linearly(regexp.MustCompile(`(?i)(?:\b(?:map|location|drop(?:ped)?|gpio|push|hair|bowling|lapel|safety)(?:\s+a)?|地图|地圖|图钉)[\s_-]*$`))
	// What only follows a noun. "Pin to 1234" is an order.
	pinTold = linearly(regexp.MustCompile(`(?i)[:=是为為は→]|->|[ \t]-[ \t]|\b(?:is|was|es|est|ist|adalah|la)\b|là|é|это|هو|هي`))
	// Whose PIN it is, or what for. A possessive must be close to it: in "our
	// channel please pin 2026", it belongs to something else.
	pinOf = linearly(regexp.MustCompile(`(?i)(?:\b|_)(?:card|bank|atm|sim|i?phone|telegram|debit|credit|account|login|unlock|door|wallet|app|device|lock|safe|tarjeta|cartão|carte|karte)(?:\b|_)|卡|银行|銀行|手机|手機|支付|取款|карт|банк|カード|카드`))
	pinMy = linearly(regexp.MustCompile(`(?i)(?:(?:\b|_)(?:my|your|his|her|our|their|mi|tu|su|meu|mon|ma|mein)(?:[\s_-]+[\p{L}\d]+)?|` + pinOf.expression + `|我的?|你的?|мой|(?:\b|_)(?:kode|mã|ma)|رمز|رقم)[\s_'s-]*$`))
)

// "1234 is your PIN"
var (
	pinFirst         = linearly(regexp.MustCompile(`(?i)(?:^|[^\d.,:/-])(\d{4,8})[\s"'*]*(?:(?:\b|_)(?:is|es|est|ist)(?:\b|_)|是|это)[ \t]*(?:your|my|the|our|tu|su|votre|ihr|mein|您的|我的|你的|ваш|мой)[ \t]*(?:[\p{L}'-]{1,24}[ \t]+){0,3}?(?:pin(?:[ -]code)?(?:\b|_)|passcode|password|密码|密碼|пин|пароль|contraseña|senha|passwort|mot de passe)`))
	pinAtEnd         = regexp.MustCompile(`(?i)pin(?:[ -]code)?\W*$`)
	postcodeEnd      = regexp.MustCompile(`(?i)(?:your|my|the|our)[ \t]+(?:(?:postal|area|local|city|delivery)[ \t]+)?pin[ -]code\W*$`)
	pinFirstLiterals = []string{"pin", "pass", "密码", "密碼", "пин", "пароль", "contraseña", "senha"}
)

// isPIN tells a PIN from a verb, a place and a postcode.
func isPIN(text string, m []int) bool {
	group := func(i int) string { return text[max(0, m[2*i]):max(0, m[2*i+1])] }
	front := before(text, m[2])
	whose := group(3)
	if otherPin.MatchString(front) || strings.Contains(strings.ToLower(whose), " map") || strings.HasPrefix(strings.ToLower(whose), " api ") {
		return false
	}
	v := group(5)
	pin := strings.EqualFold(group(1)[:min(3, len(group(1)))], "pin") // and not "暗証" or "mã truy cập"
	noun := strings.HasPrefix(group(1), "PIN") || !pin || m[4] >= 0 || pinTold.MatchString(whose+group(4))
	switch {
	case !noun && !pinMy.MatchString(front):
		return false
	// In India, PIN is the postcode. It has six digits and ends an address.
	case len(v) == 6 && pin && !strings.ContainsAny(whose+group(4), "码碼") && !strings.Contains(strings.ToLower(group(2)), "kod") && !pinMy.MatchString(front) && !pinOf.MatchString(front+whose) &&
		(m[4] >= 0 && !strings.ContainsAny(group(2), "码碼") || m[4] < 0 && strings.ContainsFunc(front, isWordRune)):
		return false
	}
	// A time, a date, a decimal or a range.
	rest := text[m[11]:]
	return len(rest) < 2 || strings.IndexByte(".,:/-", rest[0]) < 0 || !isDigit(rune(rest[1]))
}

var (
	backupLabel = linearly(labelPattern(`(?i)(?:` + backupNames + `)|(?:backup|back-up|recovery|emergency|scratch)[ _-]?(?:verification[ _-]?|login[ _-]?)?codes?|备用(?:验证)?码|備用(?:驗證)?碼|备份码|備份碼|恢复(?:代)?码|恢復(?:代)?碼|救援码|резервны\p{L}+\s+код\p{L}*|код\p{L}*\s+восстановления` +
		`|códigos? de (?:respaldo|recuperación|recuperação|backup|reserva)|codes? de (?:secours|récupération)|(?:backup|ersatz|wiederherstellungs)-?codes?|(?:バックアップ|リカバリー|復旧)\s?コード|(?:백업|복구)\s?코드`))
	backupLiterals = orPlainAll("cadangan", "pemulihan", "dự phòng", "khôi phục", "sao lưu", "yedek", "kurtarma", "استرداد", "استعادة", "احتياطي", "復原", "还原", "notfall", "backup", "back-up", "recovery", "emergency", "scratch", "备用", "備用", "备份", "備份", "恢复", "恢復", "救援", "резервн", "восстановлен", "códigos de", "código de", "codes de", "code de", "ersatz", "wiederherstellung", "コード", "코드")

	// Words may stand between the label and the codes if they end like this.
	backupIntro = regexp.MustCompile(`(?i)[:=\n]|\b(?:are|is|son|sont|sind|adalah|la)\b|là|هي|是|为|為|は`)
	backupFor   = regexp.MustCompile(`(?i)^[ \t]+for((?:[ \t]+[a-z]\w*){1,3})[ \t]`)
	// The codes may also come first.
	backupFirst = linearly(regexp.MustCompile(`([A-Za-z0-9-]*\d[A-Za-z0-9-]*(?:(?:[ ,;\t\n]|、|和|\band\b|\bor\b|\b\d{1,2}[.)])+[A-Za-z0-9-]*\d[A-Za-z0-9-]*)*)\s*(?:\b(?:are|is)(?:\s+\w+){0,2}\s+|(?:这是|是|為|为)\S{0,12})$`))
	// What may stand between two codes: marks, the number in a list, and notes.
	betweenCodes = regexp.MustCompile(`^(?:\[[xX]\]|\([^()\n\d]{1,24}\)|[①-⑳]|[^\pL\pN+$€£¥@:.?!]|\b(?:and|or|y|e|et|und|used|unused)\b|и|和|已用|已使用|未使用|\d{1,2}(?:[.):、]|[ \t]+))*`)
	// A name in front of a code on the next line, as in "GitHub: a1b2c-3d4e5".
	codeName   = regexp.MustCompile(`^[^\n]{0,32}\n[ \t]*[^\n:]{1,24}:[ \t]*`)
	threeThree = regexp.MustCompile(`^\d{3} \d{3}(?:\D|$)`)
	// Dates, and "8-digit".
	notCode = regexp.MustCompile(`^(?:20\d\d-\d\d?-\d\d?|\d\d?-\d\d?-20\d\d|\d+-(?:digit|char|character|letter|bit)s?)$`)
)

func backupCodeSpans(text string) []span {
	var found []span
	taken := 0 // everything before is part of the codes
	var labels []span
	for m := range backupLabel.find(text) {
		labels = append(labels, span{m[0], m[1]})
	}
	for k, m := range labels {
		if m.start < taken {
			continue
		}
		until := min(len(text), m.end+160) // what follows the next label is its own
		if k+1 < len(labels) {
			until = min(until, labels[k+1].start)
		}
		if codes, n := codesAt(text, m.end); n > 0 {
			found, taken = append(found, codes), codes.end
		} else if list := backupList(text, m.end, until); len(list) > 0 {
			found, taken = append(found, list...), list[len(list)-1].end
		} else if f := backupFirst.first(text[max(taken, m.start-256):m.start]); f != nil {
			if codes, n := codesAt(text, max(taken, m.start-256)+f[2]); n > 0 {
				found = append(found, codes)
			}
		}
	}
	return found
}

// backupList finds the codes that follow a label with words in between, such as
// "for GitHub:". Behind the end of the sentence, only a list on a new line counts.
func backupList(text string, label, until int) []span {
	rest := text[label:until]
	sentence := min(len(rest), 64)
	for _, end := range []string{"!", "?", ". "} {
		if i := strings.Index(rest[:sentence], end); i >= 0 {
			sentence = i
		}
	}
	var starts []int
	if f := backupFor.FindStringSubmatchIndex(rest); f != nil {
		for i := f[2] + 1; i < f[1]; i++ {
			if rest[i] == ' ' {
				starts = append(starts, i)
			}
		}
	}
	for _, in := range backupIntro.FindAllStringIndex(rest, -1) {
		starts = append(starts, in[1])
	}
	for _, i := range starts {
		if i < len(rest) && rest[i] == '\n' || i > sentence && rest[i-1] != '\n' || otherNumber.MatchString(before(rest, i)) {
			continue
		}
		codes, n := codesAt(text, label+i)
		if n == 0 || i > sentence && n == 1 {
			continue
		}
		list := []span{codes}
		// If the first code has a name on its line, so do the others.
		line := strings.LastIndexByte(rest[:i], '\n')
		for line >= 0 && codeName.MatchString(rest[line:i]) {
			name := codeName.FindString(text[codes.end:min(len(text), codes.end+64)])
			if name == "" || otherNumber.MatchString(name) {
				break
			}
			if codes, n = codesAt(text, codes.end+len(name)); n == 0 {
				break
			}
			list = append(list, codes)
		}
		return list
	}
	return nil
}

// maxCode is longer than any backup code. Without it, one endless word with many
// labels in it would be read again for each.
const maxCode = 64

// codesAt returns the list of codes at i and how many there are. A code has a
// digit, or groups of letters of the same length. A word is a code if it stands
// among others that are as long.
func codesAt(text string, i int) (codes span, n int) {
	gap := func() int { return len(betweenCodes.FindString(text[i:min(len(text), i+64)])) }
	i += gap()
	codes = span{i, i}
	size, total, alike, sure := 0, 0, 0, false
	for i < len(text) && (sure || total < 256) { // words alone are no codes
		end := i
		for end < min(len(text), i+maxCode+1) && isNameByte(text[end]) && text[end] != '.' && text[end] != '_' {
			end++
		}
		end = i + len(strings.TrimRight(text[i:end], "-"))
		if threeThree.MatchString(text[i:min(len(text), i+8)]) {
			end = i + 7
		}
		code := text[i:end]
		next, _ := utf8.DecodeRuneInString(text[end:])
		if len(code) < 4 || len(code) > maxCode || notCode.MatchString(code) || next == ':' || next >= utf8.RuneSelf && next < 0x2e80 && unicode.IsLetter(next) {
			break
		}
		digit, groups := strings.ContainsFunc(code, isDigit), groupsAlike(code)
		if groups > 0 {
			alike++
		}
		if digit || groups > 0 {
			if !sure && alike == 0 && size != 0 && len(code) != size {
				codes.start, total, n = i, 0, 0 // the words before were only words
			}
			size, sure = len(code), sure || digit || groups > 2 || alike > 1
		} else {
			if size == 0 && len(code) >= 6 {
				size = len(code)
			}
			if len(code) != size {
				break
			}
		}
		codes.end = end
		total += len(code) - strings.Count(code, "-")
		n++
		i = end
		g := gap()
		if g == 0 {
			break
		}
		i += g
	}
	if !sure || total < 6 {
		return codes, 0
	}
	return codes, n
}

// groupsAlike returns the number of groups in a code such as abcd-efgh, or 0
// if they differ in length.
func groupsAlike(code string) int {
	groups := strings.Split(code, "-")
	for _, g := range groups {
		if len(g) < 4 || len(g) != len(groups[0]) {
			return 0
		}
	}
	if len(groups) == 1 {
		return 0
	}
	return len(groups)
}

// Codes that are used once, as websites send them.
const oneTimeCode = `(?:(?:verification|verify|confirmation|security|login|log-in|sign-?in|access|auth|authentication|authorization|activation|one[- ]time|sms|2fa|two-factor|mfa)[ _-]?code|(?:verification|one[- ]time|sms|2fa|two-factor|mfa)[ _-]?(?:pin|password|passcode)|(?:\b|_)otp(?:[ _-]?(?:code|number))?(?:\b|_)` +
	`|(?:\b|_)(?:2fa|mfa)(?:\b|_)|(?:\b|_)(?:apple id|telegram|whatsapp(?: business)?|google|steam(?: guard)?|facebook|instagram|discord|signal|microsoft|amazon|paypal) code|验证码|驗證碼|校验码|校驗碼|动态码|動態碼|动态密码|登录码|登錄碼|登入碼|确认码|確認碼|код\s+(?:для\s+(?:входа|подтверждения|авторизации)|подтверждения|доступа|входа|авторизации|безопасности)|проверочный\s+код` +
	`|código de (?:verificación|verificação|confirmación|confirmação|acceso|acesso|seguridad|segurança)|code de (?:vérification|confirmation|sécurité|validation|connexion)|code d'(?:accès|authentification|activation|identification|autorisation)|(?:bestätigungs|verifizierungs|sicherheits|anmelde)code|` + codeNames + `|(?:認証|確認)(?:コード|番号)|ワンタイムパスワード|인증\s?(?:번호|코드)|확인\s?코드)`

// itIs stands behind a code: "1234 is your code".
const itIs = `(?:\b|_)(?:is|as|es|est|ist|adalah|la)(?:\b|_)|(?:l\x{e0}|هو|هي|это|é)(?:[\s:"'*]|$)`

// services are names that people also write in small letters.
const services = `google|gmail|whatsapp|wa|telegram|facebook|fb|instagram|ig|tiktok|twitter|discord|apple|microsoft|amazon|paypal|binance|signal|line|bank|zalo|momo|shopee|grab|gojek|tokopedia|dana|ovo`

const oneTimeValue = `(\d{3}[ -]\d{3}|\d{4}[ -]\d{4}|\d{4,8})`

var (
	codeAfter = linearly(labelPattern(`(?i)` + oneTimeCode + whose + gives + verb + `?` + gives + `(?:[A-Z]{1,2}-)?` + oneTimeValue))
	// "Kode verifikasi Google: 1234"
	codeService = linearly(labelPattern(`(?i)` + oneTimeCode + `((?:[ \t]+(?:(?-i:\p{Lu})|\p{Arabic}|` + services + `)[\p{L}\d.&'-]*){1,2})(?:[ \t]*[:=]|[ \t]+` + verb + `)[ \t"'*]*` + oneTimeValue))
	// "Your Uber code is 1234"
	codeYours = linearly(regexp.MustCompile(`(?i)(?:(?:\b|_)(?:your|tu|su|seu|votre|ihr|dein)|ваш)((?:[ \t]+(?:\d{1,2}[ -]digit|\p{L}[\p{L}\d.&'-]*)){0,3}?[ \t]+(?:code|código|код))(?:[ \t]*:|[ \t]+` + verb + `[ \t]*:?)[ \t]*(?:[A-Z]{1,2}-)?` + oneTimeValue))
	// The same where "your" stands behind: "Kode WhatsApp Anda: 1234"
	codeOfMine = linearly(labelPattern(`(?i)(?:` + notInWord + `(?:kode|mã)|رمز|كود)((?:[ \t]+\p{L}[\p{L}\d.&'-]*){1,3}?)[ \t]+(?:anda|kamu|của[ \t]+(?:bạn|quý khách)|(?:ال)?خاص[ةه]?[ \t]+بك)` + gives + verb + `?` + gives + oneTimeValue))
	// "WhatsApp kodunuz: 1234", and "1234 doğrulama kodunuz"
	codeTurkish      = linearly(labelPattern(`(?i)((?:\p{L}[\p{L}\d.&'-]*[ \t]+){1,3})kodunuz(?:dur)?[ \t]*:?[ \t]*` + oneTimeValue))
	codeTurkishFirst = linearly(labelPattern(`(?i)(?:^|[^\d.,:/-])` + oneTimeValue + `[ \t,:-]{1,3}((?:\p{L}[\p{L}\d.&'-]*[ \t]+){1,4}?)kodunuz`))
	// "Use code 1234 to sign in"
	codeUse = linearly(regexp.MustCompile(`(?i)(?:(?:\b|_)(?:code|use|enter)|код)[ \t]+(?:[A-Z]{1,2}-)?` + oneTimeValue + `[ \t]+(?:to[ \t]+(?:log|sign[ -]?in|verify|confirm)|для[ \t]+(?:входа|подтверждения|авторизации))`))
	// "Code: 1234. Don't tell anyone", in Russian
	codeSecret = linearly(regexp.MustCompile(`(?i)никому[^\n\d]{0,40}код\p{L}*[ \t:]{1,3}` + oneTimeValue + `|код[ \t:]{1,3}` + oneTimeValue + `[ \t.,!-]{1,4}никому`))
	// "1234 is your Example code"
	codeFirst = linearly(labelPattern(`(?i)(?:^|[^\d.,:/-]|(?-i:(?:^|[^A-Za-z0-9-])[A-Z]{1,2}-))` + oneTimeValue + `[\s"'*]*(?:` + itIs + `|是|为|為|[ \t]-[ \t]|\()(?:((?:[^\n\d.!?]|\d{1,2}[ -]?(?:digit|位|значн)){0,32}?` + oneTimeCode + `)|([ \t]*(?:(?:\b|_)(?:your|tu|su|seu|votre|ihr)|ваш)(?:[ \t]+(?:\d{1,2}[ -]digit|\p{L}[\p{L}\d.&'-]*)){0,3}?[ \t]+(?:code(?:\b|_)|código|код)))`))
	// "Your code is 1234 lines long"
	counted = regexp.MustCompile(`(?i)^[ \t]*(?:%|(?:lines?|times?|days?|years?|hours?|users?|people|visitors?|items?|files?|bytes?|characters?|errors?|warnings?|guests?|followers?|ms|sec(?:ond)?s?|min(?:ute)?s?)\b)`)

	// Codes that no website sends to sign in, besides otherNumber.
	otherCode = linearly(labelPattern(`(?i)(?:` + otherCodeNames + `)|(?:\b|_)(?:pin|promotion(?:al)?|member(?:ship)?|student|employee|customer|partner|affiliate|product|source|status|exit|http|response|item|colou?r|room|branch|post(?:al|code)?|tax|hs|naics|sort|bank|swift|team|class|course|lot|batch|model|version|style|dress|game|friend|station|airport|stock|short|meeting|registration|repair|fault|warranty|part|size|school|paint)(?:\b|_)`))

	// "Mã OTP giao dịch" is a code for a transaction, not its number.
	sureCode = linearly(labelPattern(`(?i)(?:\b|_)otp(?:\b|_)|verifikasi|xác (?:minh|nhận|thực)|doğrulama|تحقق`))
	// What a one-time code can have besides the name of a service.
	codeFor   = labelPattern(`(?i)bank|transa\p{L}*|giao dịch`)
	aboutCode = linearly(labelPattern(`(?i)(?:^|[^\p{L}])(?:request|session|error|status|expir\p{L}*|valid\p{L}*|date|time|length|id|lỗi|hata|kesalahan)(?:[^\p{L}]|$)|خط[أا]`))

	oneTimeLiterals = append(orPlainAll("kode", "mã xác", "mã otp", "mã đăng", "mã kích", "mã bảo", "của bạn", "của quý khách", "kod", "رمز", "كود", "kullanimlik", "einmal", "코드", "code", "otp", "password", "passcode", "pin", "码", "碼", "код", "código", "コード", "番号", "パスワード", "인증", "확인", "动态", "verification", "verify", "2fa", "mfa", "enter ", "use "), "mã")
)

func oneTimeCodeSpans(text, lower string) []span {
	if !containsAny(lower, oneTimeLiterals) || !strings.ContainsFunc(text, isDigit) {
		return nil
	}
	number := func(text string, m []int) bool { return !counted.MatchString(text[m[len(m)-1]:]) }
	found := valueSpans(text, codeAfter, number)
	// An order code, a promo code and the like have another word in between.
	found = append(found, valueSpans(text, codeYours, func(text string, m []int) bool {
		return number(text, m) && !isOtherCode(text[m[2]:m[3]])
	})...)
	found = append(found, valueSpans(text, codeUse, nil)...)
	found = append(found, valueSpans(text, codeService, func(text string, m []int) bool {
		return number(text, m) && !aboutCode.MatchString(text[m[2]:m[3]]) && !isOtherCode(codeFor.ReplaceAllString(text[m[2]:m[3]], ""))
	})...)
	for _, re := range []*linear{codeOfMine, codeTurkish} {
		found = append(found, valueSpans(text, re, func(text string, m []int) bool { return number(text, m) && !isOtherCode(text[m[2]:m[3]]) })...)
	}
	for m := range codeTurkishFirst.find(text) {
		if !isOtherCode(text[m[4]:m[5]]) {
			found = append(found, span{m[2], m[3]})
		}
	}
	for m := range codeSecret.find(text) {
		found = append(found, span{max(m[2], m[4]), max(m[3], m[5])})
	}
	for m := range codeFirst.find(text) {
		if m[4] >= 0 && !otherNumber.MatchString(text[m[4]:m[5]]) || m[6] >= 0 && !isOtherCode(text[m[6]:m[7]]) {
			found = append(found, span{m[2], m[3]})
		}
	}
	for i, v := range found { // "1234 5678", but not "1234 2026-12-31"
		if n := v.end - 4; v.end-v.start == 9 && text[n-1] == ' ' && isAmount(text[n:]) {
			found[i].end = n - 1
		}
	}
	return found
}

func isOtherCode(label string) bool {
	return (otherNumber.MatchString(label) || otherCode.MatchString(label)) && !sureCode.MatchString(label)
}
