package safety

import (
	"maps"
	"strings"
	"testing"
)

func init() {
	maps.Copy(secretSamples, map[string]struct {
		text string
		gone []string
	}{
		"otp":                    {"Your verification code is 482193", []string{"482193"}},
		"otp google":             {"G-482193 is your Google verification code", []string{"482193"}},
		"otp short":              {"OTP 482193", []string{"482193"}},
		"otp of a service":       {"WhatsApp Business code 482-193", []string{"482-193"}},
		"otp to verify":          {"Enter 482193 to verify your account", []string{"482193"}},
		"otp in brackets":        {"482193（QQ登录验证码），请勿告知他人", []string{"482193"}},
		"otp russian enter":      {"Код 482193 для входа", []string{"482193"}},
		"otp russian tell":       {"Никому не говорите код: 4821", []string{"4821"}},
		"otp russian quiet":      {"Код: 4821. Никому его не сообщайте", []string{"4821"}},
		"otp spanish first":      {"482193 es tu código de Example", []string{"482193"}},
		"otp german sms":         {"Ihr Bestätigungscode lautet 482193", []string{"482193"}},
		"otp korean first":       {"인증번호는 482193 입니다", []string{"482193"}},
		"otp 2fa":                {"2FA: 482193", []string{"482193"}},
		"account with #":         {"Acct # 123456789012", []string{"123456789012"}},
		"passport in parts":      {"Паспорт серия 4509 номер 123456", []string{"4509", "123456"}},
		"passport, a space":      {"Passport # AB 1234567", []string{"1234567"}},
		"id of russia":           {"СНИЛС 112-233-445 95", []string{"112-233", "95"}},
		"id of india, tax":       {"PAN: ABCDE1234F", []string{"ABCDE1234F"}},
		"ssn, short":             {"my social is 123-45-6789", []string{"123-45"}},
		"otp of eight":           {"Your verification code is 1234 5678", []string{"1234", "5678"}},
		"account in groups":      {"Account number: 123 456 789", []string{"123", "456", "789"}},
		"account in groups2":     {"Bank account 1234 5678 90", []string{"1234", "5678", "90"}},
		"routing in groups":      {"Routing number 021 000 021", []string{"021", "000"}},
		"account, lowercase":     {"iban de89 3704 0044 " + "0532 0130 00", []string{"de89", "0532"}},
		"passport, small":        {"passport: ab1234567", []string{"ab1234567"}},
		"id of spain, small":     {"dni 12345678z", []string{"12345678z"}},
		"id of singapore, s":     {"s1234567d", []string{"s1234567d"}},
		"otp, 6-digit":           {"482193 is your 6-digit verification code", []string{"482193"}},
		"otp, 6-digit code":      {"482193 is your 6-digit code", []string{"482193"}},
		"otp, your 6-digit":      {"Your 6-digit code is 482193", []string{"482193"}},
		"otp, 6 in chinese":      {"482193 是您的6位登录验证码", []string{"482193"}},
		"otp, is:":               {"Your OpenAI code is: 482193", []string{"482193"}},
		"otp, sms-pin":           {"sms-pin: 482193", []string{"482193"}},
		"sort in groups":         {"Sort code: 12 34 56", []string{"12 34", "56"}},
		"bsb":                    {"BSB 062 000", []string{"062"}},
		"account of a bank":      {"My bank is Chase, account is 123456789", []string{"123456789"}},
		"passport of":            {"Passport for Bob: E12345678", []string{"E12345678"}},
		"passport (x)":           {"Passport (Singapore): E12345678", []string{"E12345678"}},
		"ssn of":                 {"SSN for Alice: 123-45-6789", []string{"123-45"}},
		"id of hong kong, l":     {"HKID: A1234563", []string{"A1234563"}},
		"otp of ebay":            {"Your eBay code is 482193", []string{"482193"}},
		"otp of playstation":     {"Your PlayStation code is 482193", []string{"482193"}},
		"otp of teams":           {"482193 is your Microsoft Teams code", []string{"482193"}},
		"otp, dash":              {"OTP 1234-5678 USD 50.00", []string{"1234", "5678"}},
		"routing, groups":        {"Routing number: 1234 5678 9 SGD", []string{"1234", " 9 "}},
		"card, a word":           {"信用卡 6217 0000 1001 2345", []string{"6217", "2345"}},
		"otp, French, of Apple":  {"Votre code de vérification d'Apple est 482193", []string{"482193"}},
		"otp, French, of Insta":  {"Code de vérification d'Instagram : 482193", []string{"482193"}},
		"pin, French, access":    {"PIN d'accès : 4821", []string{"4821"}},
		"cvv, French, of Amex":   {"CVV d'Amex : 123", []string{"123"}},
		"passport, French, of":   {"Passeport d'Emma : AB1234567", []string{"AB1234567"}},
		"bank, French, of":       {"Compte bancaire d'Emma : 12345678901", []string{"12345678901"}},
		"license of a driver":    {"Driver's license: D1234567", []string{"D1234567"}},
		"license of drivers":     {"Drivers' licence number is D1234567", []string{"D1234567"}},
		"identity card, French":  {"Numéro de la carte d'identité : 880692310285", []string{"880692310285"}},
		"savings, French":        {"Numéro de compte d'épargne : 12345678901", []string{"12345678901"}},
		"otp, French, access":    {"Le code d'accès est 482193", []string{"482193"}},
		"otp, French, sign in":   {"Votre code d'authentification est 482193", []string{"482193"}},
		"otp, French, activate":  {"Code d'activation : 482193", []string{"482193"}},
		"otp of a shop":          {"Your McDonald's code is 482193", []string{"482193"}},
		"otp of a shop, first":   {"482193 is your McDonald's code", []string{"482193"}},
		"pin of a phone, first":  {"4821 is your phone's PIN", []string{"4821"}},
		"pin of a phone":         {"My wife's PIN is 4821", []string{"4821"}},
		"pin of a phone, French": {"Le PIN de l'iPhone est 4821", []string{"4821"}},
		"api key, French":        {"Ma clé d'API : q8Zr4LmX2vTn7KpW", []string{"q8Zr4LmX"}},
		"password, ' in it":      {"password: \"it's Tulip 4821\"", []string{"Tulip", "4821"}},
		"account of BOC":         {"中国银行的账号是12543698", []string{"12543698"}},
		"account of a payee":     {"银行转账，收款人的账号：12543698", []string{"12543698"}},
		"pin code, new":          {"482193 is your temporary PIN code", []string{"482193"}},
		"pin code, security":     {"482193 is your security PIN code", []string{"482193"}},
		"otp of icloud":          {"482193 is your iCloud code", []string{"482193"}},
		"otp of a member":        {"482193 is your member verification code", []string{"482193"}},
		"account, dashes":        {"Bank account: 1234-5678-9012 USD", []string{"1234", "9012"}},
		"account, currency":      {"Bank account: 123 456 789 USD", []string{"123", "789"}},
		"account, transfer":      {"银行转账至账号：12543698", []string{"12543698"}},
		"passport, small 2":      {"passport: ab 1234567", []string{"1234567"}},
		"otp, small name":        {"Your netflix code is 482193", []string{"482193"}},
		"otp russian for":        {"Ваш код для входа: 482193", []string{"482193"}},
		"card with a label":      {"户名 张三 卡号 6217000010012345678", []string{"6217000010012345678"}},
		"otp telegram":           {"Login code: 48219. Do not give this code to anyone", []string{"48219"}},
		"otp whatsapp":           {"Your WhatsApp code: 482-193", []string{"482-193"}},
		"otp uber":               {"Your Uber code is 4821", []string{"4821"}},
		"otp in two":             {"security code 482 193", []string{"482 193"}},
		"otp is your code":       {"4821 is your Example code", []string{"4821"}},
		"otp to sign in":         {"Use code 482193 to sign in", []string{"482193"}},
		"otp for":                {"The verification code for GitHub is 482193", []string{"482193"}},
		"otp chinese":            {"验证码：482193", []string{"482193"}},
		"otp chinese first":      {"482193 是您的登录验证码", []string{"482193"}},
		"otp chinese sms":        {"【示例】您的验证码为482193，5分钟内有效", []string{"482193"}},
		"otp chinese (x)":        {"验证码（登录）：482193", []string{"482193"}},
		"otp traditional":        {"驗證碼 482193", []string{"482193"}},
		"otp russian":            {"Код подтверждения: 482193", []string{"482193"}},
		"otp russian first":      {"482193 — ваш код подтверждения", []string{"482193"}},
		"otp russian your":       {"Ваш код: 482193", []string{"482193"}},
		"otp spanish":            {"Tu código de verificación es 482193", []string{"482193"}},
		"otp portuguese":         {"Seu código de verificação é 482193", []string{"482193"}},
		"otp french":             {"Votre code de vérification est 482193", []string{"482193"}},
		"otp german":             {"Ihr Bestätigungscode ist 482193", []string{"482193"}},
		"otp japanese":           {"認証コード：482193", []string{"482193"}},
		"otp korean":             {"인증번호 482193", []string{"482193"}},
		"security code":          {"security code: 123", []string{"123"}},

		"iban":           {"DE89 3704 0044 0532 0130 00", []string{"3704", "0130"}},
		"iban glued":     {"DE89370400440532013000", []string{"37040044"}},
		"iban letters":   {"pay to GB82 WEST 1234 5698 7654 32 please", []string{"WEST", "7654"}},
		"iban and bic":   {"IBAN: NL91ABNA0417164300 BIC ABNANL2A", []string{"0417164300"}},
		"iban norway":    {"NO93 8601 1117 947", []string{"8601", "947"}},
		"china id":       {"110101199003074514", []string{"19900307"}},
		"china id, x":    {"身份证11010519491231002X", []string{"19491231"}},
		"china id, gaps": {"110101 19900307 4522", []string{"19900307", "4522"}},
		"singapore id":   {"S8234567A", []string{"8234567"}},
		"hong kong id":   {"A123456(3)", []string{"123456"}},
		"brazil id":      {"529.982.247-25", []string{"982.247"}},
		"italy id":       {"RSSMRA85T10A562S", []string{"RSSMRA85"}},

		"ssn":              {"SSN: 123-45-6789", []string{"123-45-6789"}},
		"ssn in words":     {"my social security number is 123456789", []string{"123456789"}},
		"passport":         {"passport: AB1234567", []string{"AB1234567"}},
		"passport number":  {"Passport No. E12345678", []string{"E12345678"}},
		"passport chinese": {"护照号码：E12345678", []string{"E12345678"}},
		"passport russian": {"паспорт 4510 123456", []string{"4510 123456"}},
		"passport spanish": {"pasaporte AAB123456", []string{"AAB123456"}},
		"passport german":  {"Reisepass: C01X00T47", []string{"C01X00T47"}},
		"passport korean":  {"여권번호: M12345678", []string{"M12345678"}},
		"national id":      {"National ID: 784-1987-1234567-1", []string{"784-1987"}},
		"id of india":      {"Aadhaar 1234 5678 9012", []string{"1234 5678", "9012"}},
		"id of spain":      {"DNI: 12345678Z", []string{"12345678Z"}},
		"id of taiwan":     {"身分證字號：A123456789", []string{"A123456789"}},
		"id of korea":      {"주민등록번호 900101-1234567", []string{"900101-1234567"}},
		"id of china, bad": {"身份证号：110101199003074515", []string{"19900307"}},
		"driver's license": {"driver's license number D1234567", []string{"D1234567"}},

		"account":            {"Account number: 12345678", []string{"12345678"}},
		"account and sort":   {"Sort code 12-34-56, account no. 12345678", []string{"12-34-56", "12345678"}},
		"routing":            {"routing number 021000021", []string{"021000021"}},
		"account in context": {"Bank: Example Bank\nAccount: 000123456789", []string{"000123456789"}},
		"account dashes":     {"bank account 123-456789-001", []string{"123-456789-001"}},
		"account chinese":    {"收款账号：1234 5678 9012 3456", []string{"1234 5678", "3456"}},
		"account chinese 2":  {"开户行：示例银行\n账号：31050161393600000123", []string{"31050161"}},
		"account russian":    {"Расчётный счёт 40702810900000012345", []string{"40702810"}},
		"account russian 2":  {"р/с 40702810900000012345", []string{"40702810"}},
		"account spanish":    {"Cuenta bancaria: 1234567890", []string{"1234567890"}},
		"account french":     {"Numéro de compte : 12345678901", []string{"12345678901"}},
		"account german":     {"Kontonummer 1234567890", []string{"1234567890"}},
		"account japanese":   {"口座番号：1234567", []string{"1234567"}},
		"account korean":     {"계좌번호: 110-123-456789", []string{"110-123-456789"}},
	})
}

func TestInvoicesKeepTheRest(t *testing.T) {
	const r = SecretPlaceholder
	for in, want := range map[string]string{
		"INVOICE INV-2026-000123\nDate: 2026-12-31\nBill to: ACME Trading GmbH, Hauptstr. 12, 10115 Berlin\nVAT ID: DE123456789\n3 x Widget 401.50 EUR\nTotal: 1,204.50 EUR\nDue: 31/01/2027\nIBAN: DE89 3704 0044 0532 0130 00\nBIC: COBADEFFXXX\nReference: 20261231001": "INVOICE INV-2026-000123\nDate: 2026-12-31\nBill to: ACME Trading GmbH, Hauptstr. 12, 10115 Berlin\nVAT ID: DE123456789\n3 x Widget 401.50 EUR\nTotal: 1,204.50 EUR\nDue: 31/01/2027\nIBAN: " + r + "\nBIC: COBADEFFXXX\nReference: 20261231001",
		"Wire details\nBank: Example Bank, SWIFT EXAMUS33\nBeneficiary: Blue Sky LLC\nRouting: 021000021\nAccount: 000123456789\nAmount: $12,500.00\nBy 2026-12-31":                                                                                                        "Wire details\nBank: Example Bank, SWIFT EXAMUS33\nBeneficiary: Blue Sky LLC\nRouting: " + r + "\nAccount: " + r + "\nAmount: $12,500.00\nBy 2026-12-31",
		"发票抬头：示例科技有限公司\n税号：91310000MA1FL0XX0X\n金额：¥12,500.00\n开户行：示例银行上海分行\n账号：31050161393600000123\n付款日期：2026年12月31日":                                                                                                                                                     "发票抬头：示例科技有限公司\n税号：91310000MA1FL0XX0X\n金额：¥12,500.00\n开户行：示例银行上海分行\n账号：" + r + "\n付款日期：2026年12月31日",
		"甲方：张三，身份证号 110101199003074514，电话 13800138000，合同金额 50000 元，2026-12-31 签署":                                                                                                                                                                                          "甲方：张三，身份证号 " + r + "，电话 13800138000，合同金额 50000 元，2026-12-31 签署",
		"The tenant, Ann Example (passport E12345678), pays 2,400 USD monthly from 2027-01-01 to 2027-12-31.":                                                                                                                                                              "The tenant, Ann Example (passport " + r + "), pays 2,400 USD monthly from 2027-01-01 to 2027-12-31.",
		"IBAN DE89 3704 0044 0532 0130 00, due 12/29, ref 123": "IBAN " + r + ", due 12/29, ref 123",
		"G-482193 is your Google verification code":            "G-" + r + " is your Google verification code",
		"【示例】您的验证码为482193，5分钟内有效，请勿告诉他人":                       "【示例】您的验证码为" + r + "，5分钟内有效，请勿告诉他人",
		"482193 是您的登录验证码":                                      r + " 是您的登录验证码",
		"Your code is 4821. It expires in 10 minutes at 15:30": "Your code is " + r + ". It expires in 10 minutes at 15:30",
	} {
		if got := DefaultFilters().Apply(in); got.Text != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got.Text, want)
		}
	}
}

func TestOtherNumbersStay(t *testing.T) {
	for _, s := range []string{
		"use code 1234 to sign up for a discount", "Your order code is 48213", "Your code is 4821 lines long", "I changed your login code 1200 times", "2026 is the year your code breaks", "Error code is 482193", "gh-132737: the login code is shared", "https://example.com/sql-server-2005-about-login-passwords", "python-service-identity (18.1.0-7) unstable", "OTP team meets at 1530",
		"Account number of guests: 120000", "transit 123456 visitors", "routing table 192168001", "social 123456789 followers", "my account 123456789 was banned", "password reset link sent to bob@example.com: check4it",
		"bob@example.com:22 is the port", "account: alice / bob", "username: bob / 2024-10-12", "git@github.com:user/repo1.git", "ssh root@10.0.0.1:/var/www1", "https://accounts.google.com/signin/v2/identifier?hl=en&flowName=GlifWebSignIn",
		"https://example.com/blog/how-to-confirm-your-email-address-in-2026", "https://docs.google.com/document/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit",
		"482193 是您的优惠码", "200120 是您的邮政编码", "482193 是您的错误码", "Your promotional code is 482193", "482193 is your promotional code", "your membership code is 482193",
		"Telegram account 777123456, paid by bank transfer", "My Telegram account 777123456. The bank is closed today.", "微信账号 123456789，银行转账",
		"In our national: 50000 USD", "Identity: 123456", "PAN: 12345", "Your status code is 4004", "Your exit code is 1001", "Your product code is 123456", "Your code is 1000 ms slower",
		"https://github.com/example/login-service/commit/0123456789abcdef0123456789abcdef01234567",
		"110001 is our PIN code", "110001 is your postal PIN code", "482193 is your map pin", "Your post code is 62175", "62175 is your post code", "银行转账已完成，Telegram 的账号：12543698", "银行转账已完成，微信的账号：12543698", "信用卡 100000 JPY", "482193 is your membership code", "Your tax code is 1257", "your class code is 48213", "会员卡号 12345678", "zip code 94107", "my postal code is 482193", "邮编：200120", "promo code 482193", "use code 482193 for 10% off", "优惠码 482193", "country code 0049", "area code 4155", "error code 404", "error code: 50012", "code review at 1530", "order code is 482193", "Your order code is 482193", "your promo code: 2026", "QR code 12345678", "the code is 2026 lines long", "status code 1006", "verification codes expire in 10 minutes", "verification takes 1000 ms", "代码 482193 行", "错误码：50012", "4155 is your area code", "482193 is your order number", "login at 1530", "OTPs are 6 digits", "see RFC 6238 for OTP", "access 2026 codes",
		"SWIFT: COBADEFFXXX", "BIC DEUTDEFF500", "DE88 3704 0044 0532 0130 00", "AB12 CDEF 1234 5678 9012", "GB82 is a room", "110101199003074515", "110101199013074514", "S8234567B", "A123456(4)", "529.982.247-26", "A123456789", "12345678Z", "123-45-6789",
		"passport", "my passport expires 2027-05-01", "passport control at 1530", "护照有效期至2027年5月", "the account is active since 2026", "account: bob", "account 2", "My Telegram account: 7234567890", "Telegram ID 7234567890", "account balance: 125000.00", "the bank is open until 1800", "Bank holiday 2026-12-25", "accounts: 12", "银行 2026 年年报", "账户余额：125000.00",
		"+1 415 555 2671", "+86 138 0013 8000", "电话：13800138000", "Order #1234567890123456", "发票号：12345678", "invoice no. 12345678", "快递单号：780012345678", "1234567890", "$1,234,567.89", "2026-12-31", "31.12.2026", "VAT DE123456789", "ИНН 7707083893", "税号：91310000MA1FL0XX0X", "Tax ID 12-3456789", "ISBN 978-3-16-148410-0", "EAN 4006381333931", "flight SQ326 gate 12", "room S1234", "SKU S1234567B", "192.168.1.100", "version 529.982.247",
	} {
		if got := DefaultFilters().Apply(s); got.Secrets != 0 || got.Text != s {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
}

// What follows a number on its line stays.
func TestWhatFollowsANumberStays(t *testing.T) {
	for in, want := range map[string]string{
		"Bank account 12345678 2026-12-31 1,200.00 EUR":      "Bank account # 2026-12-31 1,200.00 EUR",
		"Account number: 1234 5678 12.12.2026":               "Account number: # 12.12.2026",
		"bank account 123 456 789 1200.50":                   "bank account # 1200.50",
		"收款账号 6217000010012345678 500元":                      "收款账号 # 500元",
		"bank account 12345678 500 USD":                      "bank account # 500 USD",
		"Sort code 12-34-56 account number 12345678 Alice":   "Sort code # account number # Alice",
		"bob@example.com:Tulip4821，张三，1200元":                 "bob@example.com:#，张三，1200元",
		"bob@example.com:Tulip4821，500元":                     "bob@example.com:#，500元",
		"bob@example.com:Tulip4821,ann@example.com:Rose7351": "bob@example.com:#,ann@example.com:#",
		"Bank account: 123456 500 USD":                       "Bank account: # 500 USD",
		"Bank account: 1234 5678 500 SGD":                    "Bank account: # 500 SGD",
		"Routing number: 123 456 789 500 USD":                "Routing number: # 500 USD",
		"OTP 1234-5678 USD 50.00":                            "OTP # USD 50.00",
		"OTP 1234 5678 USD 50.00":                            "OTP # USD 50.00",
		"Bank account: 1234 5678 500 USD 2026-12-31":         "Bank account: # 500 USD 2026-12-31",
		"OTP 4821 2026-12-31":                                "OTP # 2026-12-31",
		"OTP 4821 5000元":                                     "OTP # 5000元",
		"OTP 4821 1200.50":                                   "OTP # 1200.50",
		"setup key: jbsw y3dp ehpk 3pxp please enter it":     "setup key: # please enter it",
		"bob@example.com:Tulip4821.":                         "bob@example.com:#.",
	} {
		if got := DefaultFilters().Apply(in).Text; got != strings.ReplaceAll(want, "#", SecretPlaceholder) {
			t.Errorf("%q became %q", in, got)
		}
	}
}
