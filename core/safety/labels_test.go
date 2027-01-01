package safety

import (
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// badSeed has words of the list, but a wrong checksum, so only a label tells.
var badSeed = strings.Repeat("abandon ", 11) + "zoo"

// What needs a label, in each language of the product.
var labels = map[string]map[string][]string{
	"en":    {"password": {"Password", "Passcode"}, "pin": {"PIN", "PIN code"}, "backup": {"Backup codes", "Recovery codes"}, "code": {"Verification code", "Login code", "OTP"}, "bank": {"Bank account", "Account number"}, "id": {"National ID number", "Driver's license", "Identity card"}, "passport": {"Passport", "Passport number"}, "private": {"Private key"}, "seed": {"Seed phrase", "Recovery phrase", "Mnemonic"}, "api": {"API key", "Access key", "Access token"}},
	"zh-CN": {"password": {"密码", "登录密码"}, "pin": {"PIN 码", "PIN"}, "backup": {"备用码", "恢复码", "备用验证码"}, "code": {"验证码", "校验码", "动态码"}, "bank": {"银行账号", "银行卡号", "收款账号"}, "id": {"身份证号", "身份证", "驾驶证号"}, "passport": {"护照", "护照号"}, "private": {"私钥"}, "seed": {"助记词", "恢复短语", "种子短语"}, "api": {"API 密钥", "API密钥", "访问密钥", "访问令牌"}},
	"zh-TW": {"password": {"密碼"}, "pin": {"PIN 碼"}, "backup": {"備用碼", "備份碼", "復原碼"}, "code": {"驗證碼"}, "bank": {"銀行帳號", "銀行帳戶"}, "id": {"身分證字號", "身分證"}, "passport": {"護照", "護照號碼"}, "private": {"私鑰"}, "seed": {"助記詞", "恢復短語", "復原短語"}, "api": {"API 金鑰", "存取金鑰", "API 密鑰", "存取權杖"}},
	"ar":    {"password": {"كلمة المرور", "كلمة السر", "كلمة مرور", "وكلمة المرور", "كلمه المرور", "كلمة مرورك", "كلمة المرور الخاصة بك"}, "pin": {"رمز PIN", "الرقم السري", "الرمز السري", "رقم التعريف الشخصي"}, "backup": {"رموز الاسترداد", "الرموز الاحتياطية", "رموز احتياطية", "رموز النسخ الاحتياطي"}, "code": {"رمز التحقق", "رمز التأكيد", "رمز الدخول", "رمز تسجيل الدخول", "كود التحقق", "ورمز التحقق", "رمز التحقق الخاص بك"}, "bank": {"رقم الحساب", "رقم الحساب البنكي", "حساب بنكي", "الحساب المصرفي"}, "id": {"رقم الهوية", "بطاقة الهوية", "الرقم القومي", "رخصة القيادة"}, "passport": {"جواز السفر", "رقم جواز السفر", "جواز سفر"}, "private": {"المفتاح الخاص", "مفتاح خاص"}, "seed": {"عبارة الاسترداد", "العبارة السرية", "عبارة الاستعادة", "كلمات الاسترداد"}, "api": {"مفتاح API", "مفتاح الوصول", "رمز الوصول"}},
	"de":    {"password": {"Passwort", "Kennwort"}, "pin": {"PIN", "PIN-Code"}, "backup": {"Backup-Codes", "Wiederherstellungscodes", "Ersatzcodes"}, "code": {"Bestätigungscode", "Verifizierungscode", "Anmeldecode", "Sicherheitscode"}, "bank": {"Kontonummer", "Bankkonto"}, "id": {"Personalausweisnummer", "Ausweisnummer", "Führerschein"}, "passport": {"Reisepass", "Reisepassnummer"}, "private": {"Privater Schlüssel", "Privaten Schlüssel"}, "seed": {"Wiederherstellungsphrase", "Seed-Phrase"}, "api": {"API-Schlüssel", "Zugriffsschlüssel", "Zugangsschlüssel", "Zugriffstoken"}},
	"es":    {"password": {"Contraseña", "Contrasena"}, "pin": {"PIN", "Código PIN"}, "backup": {"Códigos de respaldo", "Códigos de recuperación", "Codigos de respaldo"}, "code": {"Código de verificación", "Codigo de verificacion", "Código de acceso", "Código de inicio de sesión"}, "bank": {"Cuenta bancaria", "Número de cuenta"}, "id": {"DNI", "Documento de identidad", "Cédula de identidad", "Licencia de conducir"}, "passport": {"Pasaporte", "Número de pasaporte"}, "private": {"Clave privada", "Llave privada"}, "seed": {"Frase de recuperación", "Frase semilla"}, "api": {"Clave de API", "Clave API", "Clave de acceso", "Token de acceso"}},
	"fr":    {"password": {"Mot de passe"}, "pin": {"Code PIN", "PIN"}, "backup": {"Codes de secours", "Codes de récupération"}, "code": {"Code de vérification", "Code de verification", "Code de connexion", "Code d'accès"}, "bank": {"Compte bancaire", "Numéro de compte"}, "id": {"Carte d'identité", "Permis de conduire"}, "passport": {"Passeport", "Numéro de passeport"}, "private": {"Clé privée", "Cle privee"}, "seed": {"Phrase de récupération", "Phrase secrète"}, "api": {"Clé d'API", "Clé API", "Clé d'accès", "Jeton d'accès"}},
	"id":    {"password": {"Kata sandi", "Kata sandi Anda", "Kode sandi"}, "pin": {"PIN", "Kode PIN", "PIN Anda"}, "backup": {"Kode cadangan", "Kode pemulihan"}, "code": {"Kode verifikasi", "Kode OTP", "Kode masuk", "Kode konfirmasi", "Kode verifikasi Anda"}, "bank": {"Nomor rekening", "Rekening bank", "No. rekening", "No rek"}, "id": {"Nomor KTP", "NIK", "KTP"}, "passport": {"Paspor", "Nomor paspor"}, "private": {"Kunci privat", "Kunci pribadi"}, "seed": {"Frasa pemulihan", "Frasa benih", "Frasa rahasia"}, "api": {"Kunci API", "Kunci akses", "Token akses"}},
	"ja":    {"password": {"パスワード"}, "pin": {"暗証番号", "PINコード"}, "backup": {"バックアップコード", "リカバリーコード", "復旧コード"}, "code": {"認証コード", "確認コード", "ログインコード", "認証番号"}, "bank": {"口座番号", "銀行口座"}, "id": {"マイナンバー", "個人番号", "運転免許証番号"}, "passport": {"パスポート", "パスポート番号", "旅券番号"}, "private": {"秘密鍵"}, "seed": {"リカバリーフレーズ", "シードフレーズ", "復元フレーズ", "ニーモニック"}, "api": {"APIキー", "アクセスキー", "アクセストークン"}},
	"ko":    {"password": {"비밀번호", "패스워드"}, "pin": {"PIN 번호", "핀 번호", "PIN"}, "backup": {"백업 코드", "복구 코드"}, "code": {"인증 코드", "인증번호", "확인 코드", "로그인 코드"}, "bank": {"계좌번호", "은행 계좌"}, "id": {"주민등록번호", "운전면허번호"}, "passport": {"여권", "여권번호"}, "private": {"개인 키", "개인키"}, "seed": {"복구 구문", "시드 구문", "니모닉"}, "api": {"API 키", "액세스 키", "액세스 토큰"}},
	"pt":    {"password": {"Senha", "Palavra-passe", "Palavra passe"}, "pin": {"PIN", "Código PIN"}, "backup": {"Códigos de backup", "Códigos de recuperação", "Códigos de reserva"}, "code": {"Código de verificação", "Codigo de verificacao", "Código de acesso", "Código de login"}, "bank": {"Conta bancária", "Número da conta", "Conta corrente"}, "id": {"CPF", "RG", "Carteira de identidade", "CNH"}, "passport": {"Passaporte", "Número do passaporte"}, "private": {"Chave privada"}, "seed": {"Frase de recuperação", "Frase semente", "Frase secreta"}, "api": {"Chave de API", "Chave da API", "Chave API", "Chave de acesso", "Token de acesso"}},
	"ru":    {"password": {"Пароль"}, "pin": {"ПИН-код", "PIN-код", "Пин"}, "backup": {"Резервные коды", "Коды восстановления"}, "code": {"Код подтверждения", "Код для входа", "Проверочный код", "Код входа"}, "bank": {"Номер счёта", "Банковский счёт", "Расчетный счет"}, "id": {"СНИЛС", "Водительское удостоверение", "Удостоверение личности"}, "passport": {"Паспорт", "Номер паспорта"}, "private": {"Приватный ключ", "Закрытый ключ"}, "seed": {"Сид-фраза", "Фраза восстановления", "Мнемоническая фраза", "Секретная фраза"}, "api": {"API-ключ", "Ключ API", "Ключ доступа", "Токен доступа"}},
	"tr":    {"password": {"Şifre", "Parola", "ŞİFRE", "ŞIFRE", "Sifre", "Şifreniz", "Şifrem", "Parolanız"}, "pin": {"PIN", "PIN kodu", "PİN", "PIN'im"}, "backup": {"Yedek kodlar", "Kurtarma kodları", "YEDEK KODLAR"}, "code": {"Doğrulama kodu", "Doğrulama kodunuz", "DOĞRULAMA KODU", "Dogrulama kodu", "Onay kodu", "Giriş kodu", "GİRİŞ KODU"}, "bank": {"Banka hesabı", "Hesap numarası", "Hesap no", "HESAP NUMARASI"}, "id": {"T.C. kimlik no", "Kimlik numarası", "TC Kimlik No", "KİMLİK NO", "Ehliyet no"}, "passport": {"Pasaport", "Pasaport numarası", "Pasaport no"}, "private": {"Özel anahtar", "ÖZEL ANAHTAR"}, "seed": {"Kurtarma ifadesi", "Gizli kelimeler", "Kurtarma kelimeleri"}, "api": {"API anahtarı", "Erişim anahtarı", "ERİŞİM ANAHTARI", "Erişim belirteci"}},
	"vi":    {"password": {"Mật khẩu", "MẬT KHẨU", "Mat khau", "Mật khẩu của bạn", "Mã truy cập", "Ma truy cap"}, "pin": {"Mã PIN", "PIN", "Ma PIN"}, "backup": {"Mã dự phòng", "Mã khôi phục", "Mã sao lưu"}, "code": {"Mã xác minh", "Mã xác nhận", "Mã xác thực", "Mã OTP", "Mã đăng nhập", "Ma xac minh", "Mã xác minh của bạn"}, "bank": {"Số tài khoản", "Tài khoản ngân hàng", "STK", "So tai khoan"}, "id": {"Số CCCD", "CMND", "Căn cước công dân", "Giấy phép lái xe"}, "passport": {"Hộ chiếu", "Số hộ chiếu", "Ho chieu"}, "private": {"Khóa riêng tư", "Khoá riêng", "Khóa cá nhân"}, "seed": {"Cụm từ khôi phục", "Cụm từ bí mật"}, "api": {"Khóa API", "Khoá API", "Khóa truy cập", "Mã truy cập API"}},
}

var labelled = map[string]struct {
	value string
	kinds Kinds
}{
	"password": {"Tulip4821", Passwords},
	"pin":      {"4821", Passwords},
	"backup":   {"a1b2c-3d4e5 f6g7h-8i9j0", Passwords},
	"code":     {"482193", Codes},
	"bank":     {"12345678901", Bank},
	"id":       {"880692310285", IDs},
	"passport": {"AB1234567", IDs},
	"private":  {"q8Zr4LmX2vTn7KpW", Keys | Wallets},
	"seed":     {badSeed, Wallets},
	"api":      {"q8Zr4LmX2vTn7KpW", Keys},
}

// written is a name as people type it: in capitals, without accents, and with
// accents that are characters of their own.
func written(language, name string) []string {
	upper := strings.ToUpper(name)
	if language == "tr" {
		upper = strings.ToUpperSpecial(unicode.TurkishCase, name)
	}
	return []string{name, upper, strings.Map(plain, name), strings.Map(plain, upper), norm.NFD.String(name), norm.NFD.String(upper)}
}

func TestLabelsInEveryLanguage(t *testing.T) {
	for language, categories := range labels {
		if len(categories) != len(labelled) {
			t.Errorf("%s has %d categories", language, len(categories))
		}
		t.Run(language, func(t *testing.T) {
			t.Parallel()
			for category, names := range categories {
				want := labelled[category]
				for _, name := range names {
					for _, name := range written(language, name) {
						for _, text := range []string{name + ": " + want.value, name + "：" + want.value, "Hi! " + name + ": " + want.value + "\nok?", "1. " + name + ":\n" + want.value} {
							rest := strings.ReplaceAll(text, want.value, SecretPlaceholder)
							for i := range kindNames {
								kind := Kinds(1 << i)
								got := DefaultFilters().WithKinds(kind).Apply(text).Text
								if kind&want.kinds != 0 && got != rest {
									t.Errorf("%s %s: %q became %q with %v", language, category, text, got, kind.Names())
								}
								// Switched off is off: no other kind hides it.
								if kind&want.kinds == 0 && got != text {
									t.Errorf("%s %s: %q became %q with only %v", language, category, text, got, kind.Names())
								}
							}
						}
					}
				}
			}
		})
	}
}

func TestKeysOfAnAPIAreNoWallets(t *testing.T) {
	hex := rawHex
	for text, want := range map[string]Kinds{
		"API 密钥: " + hex:                                  Keys,
		"访问密钥：" + hex:                                     Keys,
		"API key: " + hex:                                 Keys,
		"API_SECRET_KEY=" + hex:                           Keys,
		"AWS_SECRET_KEY=q8Zr4LmX2vTn7KpW":                 Keys,
		"Chave de API: " + hex:                            Keys,
		"مفتاح API: " + hex:                               Keys,
		"API 密钥: JBSWY3DPEHPK3PXP":                        Keys,
		"密钥: q8Zr4LmX2vTn7KpW":                            Keys,
		"钱包密钥: q8Zr4LmX2vTn7KpW":                          Wallets,
		"钱包私钥: q8Zr4LmX2vTn7KpW":                          Wallets,
		"wallet key: q8Zr4LmX2vTn7KpW":                    Wallets,
		"私钥: q8Zr4LmX2vTn7KpW":                            Keys | Wallets, // of a server or a wallet
		"secret key: q8Zr4LmX2vTn7KpW":                    Keys | Wallets,
		"Ihr API-Schlüssel lautet " + hex:                 Keys,
		"Your API key is now " + hex:                      Keys,
		"Your API key is still: " + hex:                   Keys,
		"Your API keys are " + hex:                        Keys,
		"Kunci API ialah " + hex:                          Keys,
		"API 密钥是 " + hex:                                  Keys,
		"API 密钥为 QR2VTH3WX5AZVK6L":                        Keys,
		"API 密钥改成 QR2VTH3WX5AZVK6L":                       Keys,
		"钱包密钥是 QR2VTH3WX5AZVK6L":                          Wallets,
		"APIキーは QR2VTH3WX5AZVK6L":                         Keys,
		"secret key: QR2V TH3W X5AZ VK6L":                 Keys | Wallets | Passwords,
		"wallet secret key: q8Zr4LmX2vTn7KpW":             Wallets,
		"API secret key: q8Zr4LmX2vTn7KpW":                Keys,
		"API private key: q8Zr4LmX2vTn7KpW":               Keys,
		"Clave secreta de API: q8Zr4LmX2vTn7KpW":          Keys,
		"Chave privada da API: q8Zr4LmX2vTn7KpW":          Keys,
		"Clé secrète de l’API : q8Zr4LmX2vTn7KpW":         Keys,
		"API 私钥: q8Zr4LmX2vTn7KpW":                        Keys,
		"WALLET_API_KEY=q8Zr4LmX2vTn7KpW":                 Keys,
		"API key:\n" + hex:                                Keys,
		"Kunci API Anda: " + hex:                          Keys,
		"API key is " + hex:                               Keys,
		"API_SECRET_KEY=" + strings.Repeat("ab8f75e4", 8): Keys,
		"OPENAI_API_KEY_PROD: \"" + hex + "\"":            Keys,
		"钱包密钥: QR2VTH3WX5AZVK6L":                          Wallets,
		"API 密钥: QR2V TH3W X5AZ VK6L":                     Keys,
		"钱包密钥: QR2V TH3W X5AZ VK6L":                       Wallets,
		"Kunci dompet: q8Zr4LmX2vTn7KpW":                  Wallets,
		"Khóa ví: q8Zr4LmX2vTn7KpW":                       Wallets,
		"Cüzdan anahtarı: q8Zr4LmX2vTn7KpW":               Wallets,
		"مفتاح المحفظة: q8Zr4LmX2vTn7KpW":                 Wallets,
		"Clave de la billetera: q8Zr4LmX2vTn7KpW":         Wallets,
		"Chave da carteira: q8Zr4LmX2vTn7KpW":             Wallets,
		"Clé du portefeuille : q8Zr4LmX2vTn7KpW":          Wallets,
		"Wallet-Schlüssel: q8Zr4LmX2vTn7KpW":              Wallets,
		"Ключ от кошелька: q8Zr4LmX2vTn7KpW":              Wallets,
		"ウォレットキー: q8Zr4LmX2vTn7KpW":                       Wallets,
		"지갑 키: q8Zr4LmX2vTn7KpW":                          Wallets,
		"两步验证密钥: JBSWY3DPEHPK3PXP":                        Keys | Passwords,
	} {
		for i := range kindNames {
			kind := Kinds(1 << i)
			got := DefaultFilters().WithKinds(kind).Apply(text)
			if (got.Secrets > 0) != (kind&want != 0) || got.Secrets > 0 && strings.Contains(got.Text, " VK6L") {
				t.Errorf("%q became %q with only %v", text, got.Text, kind.Names())
			}
		}
		if got := DefaultFilters().WithKinds(AllKinds &^ want).Apply(text); got.Text != text {
			t.Errorf("%q became %q without %v", text, got.Text, want.Names())
		}
	}
}

// Ordinary words must not start the expressions for names: they are slow.
func TestOrdinaryWordsAnnounceNothing(t *testing.T) {
	text := strings.ToLower("Hi team, the invoice for March is attached. Payment is due on the 15th. Please share this article with Maria, my manager, and the market team in London. The charge for the large room is 1,500 and the clerk made a small remark. Bonjour, le mari de Camille a fermé la boucle. Das Formular kommt am Montag. Hola, mañana comemos. 你好，合同我看过了，没问题，明天可以签。")
	for name, literals := range map[string][]string{"nameParts": nameParts, "seedParts": seedParts, "pinLiterals": pinLiterals, "backupLiterals": backupLiterals, "cvvLiterals": cvvLiterals, "oneTimeLiterals": oneTimeLiterals, "setupLiterals": setupLiterals, "accountWords": accountWords, "idWords": idWords} {
		for _, l := range literals {
			if strings.Contains(text, l) {
				t.Errorf("%s has %q, which is part of %q", name, l, text[max(0, strings.Index(text, l)-5):][:len(l)+10])
			}
		}
	}
}

// A label only counts for its own value, not for one further on in the line.
func TestTwoKeysInOneLine(t *testing.T) {
	const v, s, g = "Q7seT55z9mg8CNkV", "QR2VTH3WX5AZVK6L", "QR2V TH3W X5AZ VK6L"
	for _, c := range []struct {
		text string
		kind Kinds
		want string
	}{
		{"API 密钥: " + v + "，两步验证密钥: " + s, Passwords, "API 密钥: " + v + "，两步验证密钥: #"},
		{"API 密钥: " + v + "，钱包密钥: " + g, Wallets, "API 密钥: " + v + "，钱包密钥: #"},
		{"API key: " + v + ", wallet key: " + s, Wallets, "API key: " + v + ", wallet key: #"},
		{"钱包密钥: " + g + "，API 密钥: " + v, Keys, "钱包密钥: " + g + "，API 密钥: #"},
	} {
		if got := strings.ReplaceAll(DefaultFilters().WithKinds(c.kind).Apply(c.text).Text, SecretPlaceholder, "#"); got != c.want {
			t.Errorf("%q with %v:\n got %q\nwant %q", c.text, c.kind.Names(), got, c.want)
		}
	}
}

// Messages as people and services write them.
func TestSentencesInOtherLanguages(t *testing.T) {
	for in, want := range map[string]string{
		"Kode verifikasi WhatsApp Anda adalah 482193. Jangan bagikan.": "Kode verifikasi WhatsApp Anda adalah #. Jangan bagikan.",
		"482193 adalah kode verifikasi Anda":                           "# adalah kode verifikasi Anda",
		"Kode verifikasi Google: 482193":                               "Kode verifikasi Google: #",
		"Kode verifikasi whatsapp: 482193":                             "Kode verifikasi whatsapp: #",
		"Kode OTP Bank Mandiri adalah 482193":                          "Kode OTP Bank Mandiri adalah #",
		"Kode verifikasi di WhatsApp: 482193":                          "Kode verifikasi di WhatsApp: #",
		"Mã xác minh Google: 482193":                                   "Mã xác minh Google: #",
		"Mã xác minh Google là 482193":                                 "Mã xác minh Google là #",
		"رمز التحقق الخاص بك على واتساب هو ٤٨٢١٩٣":                     "رمز التحقق الخاص بك على واتساب هو #",
		"رمز تحقق واتساب: 482193":                                      "رمز تحقق واتساب: #",
		"Verification code Google: 482193":                             "Verification code Google: #",
		"كلمة مرور حسابك: Tulip4821":                                   "كلمة مرور حسابك: #",
		"كلمة مرور حسابي هي Tulip4821":                                 "كلمة مرور حسابي هي #",
		"رقمي السري: 4821":                                             "رقمي السري: #",
		"رقم هويتي: ١٠٢٣٤٥٦٧٨٩":                                        "رقم هويتي: #",
		"رقم إقامتك: 1023456789":                                       "رقم إقامتك: #",
		"جواز سفري: B1234567":                                          "جواز سفري: #",
		"رقم جوازي: B1234567":                                          "رقم جوازي: #",
		"Pasaportum: U12345678":                                        "Pasaportum: #",
		"Kata sandiku: Tulip4821":                                      "Kata sandiku: #",
		"Rekeningku: 1234567890":                                       "Rekeningku: #",
		"Pasporku: B1234567":                                           "Pasporku: #",
		"PINku: 4821":                                                  "PINku: #",
		"Your Postman code is 482193":                                  "Your Postman code is #",
		"Your Postmates code is 482193":                                "Your Postmates code is #",
		"Mã OTP giao dịch của bạn là 482193":                           "Mã OTP giao dịch của bạn là #",
		"Mã OTP giao dịch của quý khách là 482193":                     "Mã OTP giao dịch của quý khách là #",
		"Kode OTP transaksi Anda: 482193":                              "Kode OTP transaksi Anda: #",
		"Kode OTP Transaksi: 482193":                                   "Kode OTP Transaksi: #",
		"パスワードは Tulip4821 です":                                          "パスワードは # です",
		"パスワードはTulip4821です":                                            "パスワードは#です",
		"비밀번호는 Tulip4821 입니다":                                          "비밀번호는 # 입니다",
		"Your OTP is 482193. OTP Ref: 7419":                            "Your OTP is #. OTP Ref: 7419",
		"OTP: 482193\nOTP Reference Number: 724613":                    "OTP: #\nOTP Reference Number: 724613",
		"Das Passwort lautet Tulip4821":                                "Das Passwort lautet #",
		"The password is now Tulip4821":                                "The password is now #",
		"Your OTP Number is 482193":                                    "Your OTP Number is #",
		"Your OTP number is 482193":                                    "Your OTP number is #",
		"OTP number: 482193":                                           "OTP number: #",
		"Kode keamanan kartu: 123":                                     "Kode keamanan kartu: #",
		"Mã bảo mật: 123":                                              "Mã bảo mật: #",
		"Güvenlik kodu: 123":                                           "Güvenlik kodu: #",
		"رمز الأمان: ١٢٣":                                              "رمز الأمان: #",
		"Kunci penyiapan: JBSWY3DPEHPK3PXP":                            "Kunci penyiapan: #",
		"Khóa thiết lập: JBSWY3DPEHPK3PXP":                             "Khóa thiết lập: #",
		"Kurulum anahtarı: JBSWY3DPEHPK3PXP":                           "Kurulum anahtarı: #",
		"مفتاح الإعداد: JBSWY3DPEHPK3PXP":                              "مفتاح الإعداد: #",
		"Kode WhatsApp Anda: 482-193":                                  "Kode WhatsApp Anda: #",
		"Jangan berikan kode OTP 482193 kepada siapa pun":              "Jangan berikan kode OTP # kepada siapa pun",
		"PIN Anda adalah 4821":                                         "PIN Anda adalah #",
		"Kata sandi saya Tulip4821 ya":                                 "Kata sandi saya # ya",
		"Kata sandi Anda adalah Tulip4821":                             "Kata sandi Anda adalah #",
		"Transfer ke rekening BCA 1234567890 a.n. Budi":                "Transfer ke rekening BCA # a.n. Budi",
		"No. rek 1234567890 a.n. Budi":                                 "No. rek # a.n. Budi",
		"NIK saya 3171012345678901":                                    "NIK saya #",
		"Mã xác minh Google của bạn là 482193":                         "Mã xác minh Google của bạn là #",
		"Ma OTP cua quy khach la 482193. Khong chia se ma nay.":        "Ma OTP cua quy khach la #. Khong chia se ma nay.",
		"482193 là mã xác minh của bạn":                                "# là mã xác minh của bạn",
		"Mã Zalo của bạn: 482193":                                      "Mã Zalo của bạn: #",
		"Mật khẩu của tôi là Tulip4821":                                "Mật khẩu của tôi là #",
		"Mật khẩu wifi: Tulip4821":                                     "Mật khẩu wifi: #",
		"Mã PIN của tôi là 4821":                                       "Mã PIN của tôi là #",
		"STK 1234567890 Vietcombank":                                   "STK # Vietcombank",
		"Chuyển vào số tài khoản 1234567890 ngân hàng ACB":             "Chuyển vào số tài khoản # ngân hàng ACB",
		"Số hộ chiếu của tôi: B1234567":                                "Số hộ chiếu của tôi: #",
		"CCCD 001099012345 cấp năm 2021":                               "CCCD # cấp năm 2021",
		"WhatsApp doğrulama kodunuz: 482193":                           "WhatsApp doğrulama kodunuz: #",
		"Doğrulama kodunuz 482193. Kimseyle paylaşmayın.":              "Doğrulama kodunuz #. Kimseyle paylaşmayın.",
		"482193 doğrulama kodunuz":                                     "# doğrulama kodunuz",
		"Instagram kodunuz: 482 193":                                   "Instagram kodunuz: #",
		"Tek kullanımlık şifreniz: 482193":                             "Tek kullanımlık şifreniz: #",
		"Şifrem Tulip4821":                                             "Şifrem #",
		"Wifi şifresi: Tulip4821":                                      "Wifi şifresi: #",
		"PIN kodum 4821":                                               "PIN kodum #",
		"Hesap numaram 1234567890":                                     "Hesap numaram #",
		"Pasaport numaram U12345678":                                   "Pasaport numaram #",
		"TC kimlik numaram 10000000146":                                "TC kimlik numaram #",
		"رمز التحقق الخاص بك هو 482193":                                "رمز التحقق الخاص بك هو #",
		"رمز التحقق: ٤٨٢١٩٣":                                           "رمز التحقق: #",
		"رمز التحقق هو ۴۸۲۱۹۳، لا تشاركه":                              "رمز التحقق هو #، لا تشاركه",
		"482193 هو رمز التحقق الخاص بك":                                "# هو رمز التحقق الخاص بك",
		"كود واتساب الخاص بك: 482-193":                                 "كود واتساب الخاص بك: #",
		"كلمة المرور الخاصة بي هي Tulip4821":                           "كلمة المرور الخاصة بي هي #",
		"كَلِمَة المُرُور: Tulip4821":                                  "كَلِمَة المُرُور: #",
		"كلمة الــمرور: Tulip4821":                                     "كلمة الــمرور: #",
		"\u200fكلمة السر:\u200e Tulip4821":                             "\u200fكلمة السر:\u200e #",
		"الرقم السري للبطاقة: ٤٨٢١":                                    "الرقم السري للبطاقة: #",
		"وكلمة السر: Tulip4821 والرمز السري: 4821":                     "وكلمة السر: # والرمز السري: #",
		"رقم الحساب: ١٢٣٤٥٦٧٨٩٠":                                       "رقم الحساب: #",
		"رقم جواز السفر: A12345678":                                    "رقم جواز السفر: #",
		"رقم الهوية 1023456789":                                        "رقم الهوية #",
		"Compte d’épargne 12543698":                                    "Compte d’épargne #",
		"Numéro de compte d'épargne\n12543698":                         "Numéro de compte d'épargne\n#",
		"La contraseña es Tulip4821":                                   "La contraseña es #",
		"Rekening Bank Mandiri: 1234567890":                            "Rekening Bank Mandiri: #",
		"Số tài khoản Vietcombank: 1234567890":                         "Số tài khoản Vietcombank: #",
		"Kata sandi WiFi: Tulip4821":                                   "Kata sandi WiFi: #",
		"كلمة مرور الواي فاي: Tulip4821":                               "كلمة مرور الواي فاي: #",
		"رمز التحقق لواتساب: 482193":                                   "رمز التحقق لواتساب: #",
		"Contraseña del wifi: Tulip4821":                               "Contraseña del wifi: #",
		"Senha do wifi: Tulip4821":                                     "Senha do wifi: #",
		"Mot de passe de l’application : Tulip4821":                    "Mot de passe de l’application : #",
		"Le mot de passe est Tulip4821":                                "Le mot de passe est #",
		"A senha é Tulip4821":                                          "A senha é #",
		"Das Passwort ist Tulip4821":                                   "Das Passwort ist #",
		"La clave de API es q8Zr4LmX2vTn7KpW":                          "La clave de API es #",
	} {
		if got := strings.ReplaceAll(DefaultFilters().Apply(in).Text, SecretPlaceholder, "#"); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
	for _, s := range []string{
		"Saya lupa kata sandi", "Kata sandi minimal 8 karakter", "Kode promo: 482193", "Kode pos: 12345", "Nomor pesanan: 482193", "Kode promo Anda: 482193", "Rapat jam 1530", "Harga Rp 1500000", "Ganti kata sandi Anda sebelum 2026", "Nomor telepon: 081234567890", "Kode verifikasi berlaku 10 menit", "Paspor saya habis masa berlakunya 2027", "Rekening saya kosong", "Sandi: halo", "pusat akses 2026", "Transaksi: " + rawHex, "PIN berlaku sampai 2027-05-01",
		"Tôi quên mật khẩu", "Mật khẩu phải có ít nhất 8 ký tự", "Mã giảm giá: 482193", "Mã đơn hàng: 482193", "Mã bưu điện: 700000", "Mã giảm giá của bạn: 482193", "Số điện thoại: 0912345678", "Giá 1500000 đồng", "Mã xác minh hết hạn sau 10 phút", "Hộ chiếu hết hạn năm 2027", "Năm 2026 là năm tốt", "Họp lúc 1530", "Mã giao dịch: " + rawHex, "Tài khoản Telegram: 12543698", "ma 2026",
		"Şifremi unuttum", "Şifre en az 8 karakter olmalı", "Şifreleme: AES256", "İndirim kodu: 482193", "Posta kodu: 34000", "Sipariş numarası: 482193", "İndirim kodunuz: 482193", "Telefon: 05321234567", "Fiyat 1500 TL", "Doğrulama kodu 10 dakika geçerli", "Pasaportum 2027'de bitiyor", "Toplantı 1530'da", "İşlem: " + rawHex, "Telegram hesabım: 12543698", "parolayı değiştir 2026",
		"نسيت كلمة المرور", "كلمة سريعة 2026", "رمز الخصم: 482193", "رقم الطلب: 482193", "الرمز البريدي: 12345", "رقم الهاتف: 0501234567", "السعر 1500 ريال", "رمز التحقق صالح لمدة 10 دقائق", "ينتهي جواز السفر في 2027", "الاجتماع الساعة 1530", "رقم المعاملة: " + rawHex, "حساب تيليجرام: 12543698", "رمز المنتج: 482193", "في عام ٢٠٢٦", "رقم الفاتورة: 12345678",
		"Compte d’utilisateur 12543698", "Compte  d’utilisateur 12543698", "Compte\td'utilisateur : 12543698", "Le mot de passe est obligatoire.", "Le mot de passe est bloqué.", "La contraseña es obligatoria", "La contraseña es incorrecta.", "A senha é obrigatória", "Das Passwort ist falsch", "Kata sandi adalah rahasia", "Kata sandi Anda salah", "Mật khẩu là bắt buộc", "كلمة المرور هي سر", "Пароль это секрет", "Kargo takip kodunuz: 482193", "Mã giao dịch của bạn: 482193", "Kode transaksi Anda: 482193", "Kode resi Anda: 482193", "Kode booking Anda: 482193", "Rezervasyon kodunuz: 482193", "Mã đặt chỗ của bạn: 482193", "رمز التتبع الخاص بك: 482193", "رمز الحجز الخاص بك: 482193", "Verification code Error: 482193", "API keys are 32-character strings", "Passwords are 8-digit numbers", "Tokens are sha256-hashed", "Access tokens are base64url-encoded", "OTP Order Number: 724613", "OTP Request ID: 724613", "OTP Phone Number: 12345678", "OTP Serial Number: 724613", "Kode OTP Nomor Pesanan: 724613", "パスワードは2026/10/23に変更しました", "비밀번호는 2026-10-23에 변경했습니다", "パスワードは8文字以上です", "パスワードが違います", "비밀번호는 8자 이상", "パスワードは2026年に変更しました", "OTP Expiry Date: 2026-10-23", "Mã giao dịch của bạn là 482193",
		"Mot de passe de 8 caractères", "Le mot de passe de Bob a changé en 2026", "Hash giao dịch: " + rawHex, "عنوان المحفظة: " + rawHex,
		"Die API-Schlüssel laufen 2026 ab", "La clave es la paciencia", "La clave del éxito 2026", "Chave do carro 2026", "Ключ к успеху 2026", "La llave 2026", "Clé USB 64GB", "Código postal: 28013", "Código promocional: 482193", "키 180cm", "キーボード2026", "APIキーの有効期限は2026年です", "RG 2026", "Kennwort vergessen", "la palabra clave: verano2026",
	} {
		if got := DefaultFilters().Apply(s); got.Text != s {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
}
