package safety

import (
	"regexp"
	"strings"
)

// This file finds numbers of bank accounts and identity papers. An IBAN and some
// identity numbers have check digits or a form of their own. The others are only
// digits, so a label must say what they are. Codes of banks (BIC), tax numbers of
// companies and amounts are public in an invoice and stay.

// ibanLengths has the length of an IBAN for each country.
var ibanLengths = func() map[string]int {
	m := map[string]int{}
	for _, c := range strings.Fields("AD24 AE23 AL28 AT20 AZ28 BA20 BE16 BG22 BH22 BI27 BR29 BY28 CH21 CR22 CY28 CZ24 DE22 DJ27 DK18 DO28 EE20 EG29 ES24 FI18 FK18 FO18 FR27 GB22 GE22 GI23 GL18 GR27 GT28 HN28 HR21 HU28 IE22 IL23 IQ23 IS26 IT27 JO30 KW30 KZ20 LB28 LC32 LI21 LT20 LU20 LV21 LY25 MC27 MD24 ME22 MK19 MN20 MR27 MT31 MU30 NI28 NL18 NO15 OM23 PK24 PL28 PS29 PT25 QA29 RO24 RS22 RU33 SA24 SC31 SD18 SE24 SI19 SK24 SM27 SO23 ST25 SV28 TL23 TN24 TR26 UA29 VA22 VG24 XK20 YE30") {
		m[c[:2]] = int(c[2]-'0')*10 + int(c[3]-'0')
	}
	return m
}()

func ibanSpans(text string) []span {
	var found []span
	for i := 0; i+15 <= len(text); i++ {
		if !isLetter(rune(text[i])) || !isLetter(rune(text[i+1])) || !isDigit(rune(text[i+2])) || !isDigit(rune(text[i+3])) || isAlnumAt(text, i-1) {
			continue
		}
		iban := make([]byte, 0, 34)
		end := i
		want := ibanLengths[strings.ToUpper(text[i:i+2])]
		for ; len(iban) < want && end < len(text); end++ {
			c := text[end]
			if isDigit(rune(c)) || isUpper(rune(c)) {
				iban = append(iban, c)
			} else if isLower(rune(c)) {
				iban = append(iban, c-'a'+'A')
			} else if c != ' ' && c != '-' || text[end-1] == c {
				break
			}
		}
		if len(iban) == 0 || len(iban) != want || isAlnumAt(text, end) {
			continue
		}
		rest := 0 // modulo 97, with the first four behind the others
		for k := range iban {
			if c := iban[(k+4)%len(iban)]; isDigit(rune(c)) {
				rest = (rest*10 + int(c-'0')) % 97
			} else {
				rest = (rest*100 + int(c-'A') + 10) % 97
			}
		}
		if rest == 1 {
			found = append(found, span{i, end})
			i = end - 1
		}
	}
	return found
}

const (
	accountValue = `(\d+)` // where it starts, see accountAt
	number       = `(?:[ \t]*(?:numbers?|num|nomor|numara\p{L}*|số|رقم|no|nr|nº|n°|№)(?:\b|_)\.?)?`
)

var (
	accountLabel = linearly(labelPattern(`(?i)(?:` + notInWord + `(?:bank[ _-]?(?:account|acct)` + number + `|(?:account|acct)[ _-]?(?:#|(?:numbers?|num|no|nr)(?:\b|_)\.?)|a/c` + number + `|(?:aba[ _-]?)?routing` + number + `|aba` + number + `|sort[ _-]?code|bsb|transit[ _-]?(?:numbers?|no\b\.?)|cuenta(?: bancaria| corriente)?|clabe|conta(?: corrente| bancária)|(?:numéro de )?compte(?: bancaire| courant| d'épargne)?|konto(?:nummer|-?nr\.?)?|р/с|к/с|расч[её]тн\p{L}+\s+сч[её]т\p{L}*|банковск\p{L}+\s+сч[её]т\p{L}*|лицев\p{L}+\s+сч[её]т\p{L}*|номер\s+сч[её]та)` +
		`|(?:银行|收款|对公|开户|付款|打款|汇款|銀行|匯款)(?:账|帐|賬|帳)(?:户|号|戶|號)|(?:银行|储蓄|借记|信用)卡号?|(?:^|[^\p{Han}])卡号|口座(?:番号)?|계좌(?:\s?번호)?|` + accountNames + `)` + whose + gives + verb + `?` + gives + accountValue))
	// "Account" alone can be one of any service. Next to a bank, it is not, unless
	// the word in front names another service.
	accountPlain = linearly(labelPattern(`(?i)(?:(?:^|[^\p{L}\s])\s*|\n\s*|` + notInWord + `(?:my|our|your|his|her|their|the|this|new|old|to|from|of|in|into|and|beneficiary|savings?|checking|current|deposit|payee|company|business|usd|eur|gbp|наш|мой|на|minha|sua|ke|vào|tới|đến|إلى|في)[ \t]+|至|到|入|给|向|[我你您他她]的|(?:行|收款人|对方|客户)的|(?:我们|公司)的?|我)(?:account|acct|сч[её]т|conta|tài khoản|hesap|hesabi\p{L}*|(?:ال|لل)?حساب(?:ي|ك)?|账号|帐号|账户|賬號|帳號)` + gives + verb + `?` + gives + accountValue))
	aboutBanks   = linearly(labelPattern(`(?i)ngân hàng|(?:\b|_)banka(?:\b|_|si)|بنك|مصرف|(?:\b|_)banks?(?:\b|_)|(?:\b|_)swift(?:\b|_)|(?:\b|_)bic(?:\b|_)|(?:\b|_)iban(?:\b|_)|routing|sort code|beneficiary|开户|開戶|银行|銀行|支行|工行|农行|建行|中行|招行|交行|банк|(?:\b|_)banco(?:\b|_)|(?:\b|_)banque(?:\b|_)`))
	numberOf     = regexp.MustCompile(`(?i)numbers?[ \t]+of[ \t]+\p{L}+s\b`) // "account number of guests"
	// What begins like another group of the number, but is a date or an amount.
	notGroup = regexp.MustCompile(`^(?:(?:19|20)\d\d[-/.]\d{1,2}[-/.]\d{1,2}(?:\D|$)|\d{1,2}-\d{1,2}-(?:19|20)\d\d(?:\D|$)|\d{1,2}[/.]\d{1,2}[/.]\d{2,4}|\d{1,2}:\d\d|\d+[.,]\d|\d+ ?[€$£¥₽年月元円원])`)
	currency = regexp.MustCompile(`^\d+ ?(?:USD[TC]?|EUR|GBP|CNY|RMB|RUB|JPY|INR|BRL|SGD|HKD|TWD|KRW|AUD|CAD|CHF|NZD|THB|VND|IDR|MYR|PHP|TRY|AED|SAR|MXN|PLN|SEK|NOK|DKK|CZK|HUF|ILS|ZAR|UAH|KZT|руб)`)
	// "1234 USD 50": the currency belongs to what follows.
	currencyFirst = regexp.MustCompile(`^\d+ ?(?:[A-Z]{3,4}|[€$£¥₽]) ?\d+(?:[^\d-]|$)`)
	routingLabel  = regexp.MustCompile(`(?i)routing|\baba\b`)
	cardWithoutNo = regexp.MustCompile(`卡[^\p{Han}]*$`)
	accountWords  = orPlainAll("rek", "khoản", "stk", "số tk", "hesap", "hesab", "حساب", "acc", "a/c", "aba", "routing", "sort", "bsb", "transit", "cuenta", "clabe", "conta", "compte", "konto", "р/с", "к/с", "сч", "账", "帐", "賬", "帳", "卡号", "银行卡", "储蓄卡", "借记卡", "信用卡", "口座", "계좌")
)

func accountSpans(text, lower string) []span {
	if !containsAny(lower, accountWords) {
		return nil
	}
	var found []span
	add := func(re *linear, near bool) {
		for m := range re.find(text) {
			label, size := text[m[0]:m[2]], 0
			// "Compte d'utilisateur" is one of any service.
			words := strings.Join(strings.Fields(strings.ToLower(label)), " ")
			if strings.Contains(strings.ReplaceAll(words, "compte d'épargne", ""), "compte d'") {
				continue
			}
			if routingLabel.MatchString(label) {
				size = 9
			}
			v := accountAt(text, m[2], size)
			if cardWithoutNo.MatchString(label) && len(digitsOf(text[v.start:v.end])) < 12 { // an amount
				continue
			}
			if v.end == v.start || numberOf.MatchString(text[m[0]:v.start]) || near && !aboutBanks.MatchString(text[max(0, m[0]-80):min(len(text), v.end+80)]) {
				continue
			}
			found = append(found, v)
		}
	}
	add(accountLabel, false)
	add(accountPlain, true)
	return found
}

// accountAt returns the account number at i, in one piece or in groups, without
// a date or an amount behind it. It is empty if there is none. If want isn't 0,
// the number has that many digits.
func accountAt(text string, i, want int) span {
	v, digits, size := span{i, i}, 0, 0 // size of the group before
	for at := i; digits < 34; {
		n := at
		for n < len(text) && isDigit(rune(text[n])) {
			n++
		}
		if n == at || n-at > 24 || isAlnumAt(text, n) {
			break
		}
		// Which group is the amount? One as long as the others or with a single
		// digit is not, unless the number is complete.
		ahead := text[at:min(len(text), at+40)]
		if digits == 0 && notGroup.MatchString(ahead) || digits > 0 && text[at-1] == ' ' && digits+n-at != want &&
			(notGroup.MatchString(ahead) || digits >= 6 && n-at > 1 && n-at != size && isAmount(ahead)) || digits > 0 && digits == want {
			break
		}
		if digits >= 7 && v.end-i == digits && text[v.end] == ' ' { // the first piece was all of it
			break
		}
		size = n - at
		digits += size
		v.end = n
		if n+1 >= len(text) || text[n] != ' ' && text[n] != '-' {
			break
		}
		at = n + 1
	}
	if digits < 6 || counted.MatchString(text[v.end:]) {
		return span{i, i}
	}
	return v
}

// isAmount reports an amount of money, or a date, at the start of s.
func isAmount(s string) bool {
	s = s[:min(len(s), 40)]
	return notGroup.MatchString(s) || currency.MatchString(s) && !currencyFirst.MatchString(s)
}

func digitsOf(s string) string {
	return strings.Map(func(r rune) rune {
		if isDigit(r) {
			return r
		}
		return -1
	}, s)
}

var (
	// Numbers that are known by their form and check digits.
	idShapes = []struct {
		re    *regexp.Regexp
		valid func(string) bool
	}{
		{regexp.MustCompile(`\d{6} ?\d{8} ?\d{3}[\dXx]`), isChineseID},
		{regexp.MustCompile(`(?i)[STFGM]\d{7}[A-Z]`), isSingaporeID},
		{regexp.MustCompile(`(?i)[A-Z]{1,2}\d{6}\([\dA]\)`), isHongKongID},
		{regexp.MustCompile(`\d{3}\.\d{3}\.\d{3}-\d{2}`), isBrazilianID},
		{regexp.MustCompile(`(?i)[A-Z]{6}\d{2}[A-EHLMPRST]\d{2}[A-Z]\d{3}[A-Z]`), nil}, // Italy
	}

	ssn      = linearly(regexp.MustCompile(`(?i)(?:\b|_)(?:ssn|social(?: security)?)` + number + whose + gives + verb + `?` + gives + `(\d{3}[ -]?\d{2}[ -]?\d{4})`))
	passport = linearly(labelPattern(`(?i)(?:` + passportNames + `|passports?|护照|護照|паспорт\p{L}*|pasaporte|passaporte|passeport|reisepass(?:nummer)?|パスポート|旅券|여권)` + number + `(?:号码?|號碼?|番号|\s?번호|\s+номер|\s+серия)?` + whose + gives + verb + `?` + gives + `(\d{4} \d{6}|\d{2} ?\d{2},?\s+номер:?\s+\d{6}|\d{2} \d{2} \d{6}|(?-i:[A-Za-z]{1,2} \d{6,8}|[A-Z0-9]{6,10}|[a-z]{1,3}\d{6,8}[a-z]?))`))
	idLabel  = linearly(labelPattern(`(?i)(?:` + idNames + `|(?:\b|_)(?:national|identity|citizen)(?: (?:id|card|numbers?|no\b\.?)){1,3}|(?:\b|_)id card` + number + `|(?:\b|_)national insurance` + number + `|(?:\b|_)(?:driver(?:['\x60]?s|s')?|driving) licen[cs]e` + number + `|(?:\b|_)(?:dni|nie|nif|cpf|curp|nric|nino|hkid|aadhaar|aadhar|steuer-?id)(?:\b|_)` + number + `|(?:\b|_)codice fiscale|(?:\b|_)personalausweis(?:nummer)?|carte d['\x60]identité|documento de identidad|снилс|身份证(?:号码?)?|身分證(?:字號|號碼?)?|证件号码?|證件號碼?|驾驶证号?|マイナンバー|個人番号|주민등록번호|운전면허\s?번호)` +
		whose + gives + verb + `?` + gives + `((?-i:\d{4} \d{4} \d{4}|\d{3}-\d{3}-\d{3} \d{2}|[A-Z]{2} \d{2} \d{2} \d{2} [A-Z]|[a-z]{1,5}\d{4,}[a-z]?|\d{6,}[a-z]|[A-Z]{0,5}\d[\dA-Z.-]{3,20}[\dA-Z]))`))
	pan     = linearly(regexp.MustCompile(`(?i)(?:\b|_)pan(?: card)?(?:\b|_)` + number + gives + verb + `?` + gives + `((?-i:[A-Z]{5}\d{4}[A-Z]))`)) // tax number in India
	idWords = orPlainAll("pasaport", "paspor", "chiếu", "جواز", "ktp", "nik", "cccd", "cmnd", "cước", "chứng minh", "lái xe", "kimlik", "tckn", "nüfus", "ehliyet", "هوي", "قومي", "رخص", "قام", "ausweis", "führerschein", "cédula", "conduc", "condui", "carteira", "cnh", "rg:", "rg :", "rg n", "удостоверени", "免許", "ssn", "social", "pass", "pasaporte", "reisepass", "护照", "護照", "паспорт", "パスポート", "旅券", "여권", "national", "identi", "citizen", "id card", "licen", "dni", "nie", "nif", "cpf", "curp", "nric", "nino", "hkid", "aadha", "pan", "steuer", "codice", "personalausweis", "снилс", "身份", "身分", "证件", "證件", "驾驶", "マイナンバー", "個人番号", "주민", "면허")
)

func idSpans(text, lower string) []span {
	var found []span
	if strings.ContainsFunc(text, isDigit) {
		for _, shape := range idShapes {
			for _, m := range shape.re.FindAllStringIndex(text, -1) {
				if !isAlnumAt(text, m[0]-1) && !isAlnumAt(text, m[1]) && (shape.valid == nil || shape.valid(strings.ToUpper(text[m[0]:m[1]]))) {
					found = append(found, span{m[0], m[1]})
				}
			}
		}
	}
	if !containsAny(lower, idWords) {
		return found
	}
	valid := func(text string, m []int) bool {
		v := text[m[len(m)-2]:m[len(m)-1]]
		digits := len(digitsOf(v)) // few digits with a point are a version
		return !isAlnumAt(text, m[len(m)-1]) && digits >= 4 && (digits >= 9 || !strings.Contains(v, ".")) && !counted.MatchString(text[m[len(m)-1]:]) && !notCode.MatchString(v)
	}
	for _, re := range []*linear{ssn, passport, idLabel, pan} {
		for _, v := range valueSpans(text, re, valid) {
			found = append(found, span{withLinked(text, v.start), v.end})
		}
	}
	return found
}

// isChineseID: a region, a date of birth, a number and a check digit.
func isChineseID(v string) bool {
	v = strings.ReplaceAll(v, " ", "")
	if len(v) != 18 || v[0] < '1' || v[0] > '9' || v[6:10] < "1900" || v[6:10] > "2099" || v[10:12] < "01" || v[10:12] > "12" || v[12:14] < "01" || v[12:14] > "31" {
		return false
	}
	sum := 0
	for i, weight := range []int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2} {
		sum += weight * int(v[i]-'0')
	}
	return "10X98765432"[sum%11] == v[17]
}

func isSingaporeID(v string) bool {
	sum := map[byte]int{'T': 4, 'G': 4, 'M': 3}[v[0]]
	for i, weight := range []int{2, 7, 6, 5, 4, 3, 2} {
		sum += weight * int(v[i+1]-'0')
	}
	letters := map[byte]string{'S': "JZIHGFEDCBA", 'T': "JZIHGFEDCBA", 'F': "XWUTRQPNMLK", 'G': "XWUTRQPNMLK", 'M': "XWUTRQPNJLK"}[v[0]]
	return letters[sum%11] == v[8]
}

func isHongKongID(v string) bool {
	letters, rest := v[:len(v)-9], v[len(v)-9:]
	sum := 36 * 9 // one letter is written with a space in front
	if len(letters) == 2 {
		sum = (int(letters[0]-'A') + 10) * 9
	}
	sum += (int(letters[len(letters)-1]-'A') + 10) * 8
	for i := range 6 {
		sum += int(rest[i]-'0') * (7 - i)
	}
	check := int(rest[7] - '0')
	if rest[7] == 'A' {
		check = 10
	}
	return (sum+check)%11 == 0
}

func isBrazilianID(v string) bool {
	d := digitsOf(v)
	if strings.Trim(d, d[:1]) == "" {
		return false
	}
	for _, n := range []int{9, 10} {
		sum := 0
		for i := range n {
			sum += int(d[i]-'0') * (n + 1 - i)
		}
		if sum*10%11%10 != int(d[n]-'0') {
			return false
		}
	}
	return true
}
