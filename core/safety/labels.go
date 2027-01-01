package safety

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// This file has what the languages of the product call a secret, besides the
// English and Chinese names, which are next to the rules that use them. Each is
// a part of a regular expression for labelPattern, so the letters can be typed
// without their accents. The text has gone through legible: a Turkish ı is an i,
// and Arabic digits are 0-9.
//
// Arabic has "the", "and" and "with" in one word with the noun: "وكلمة المرور".
// That needs nothing, because these names may stand behind another letter.

// ofMine follows a name in some languages: "Kode verifikasi Anda", "PIN của bạn".
const ofMine = `(?:(?:[ \t]+\p{L}[\p{L}.&'-]*)?[ \t]+(?:anda|kamu|saya|của[ \t]+(?:bạn|tôi|mình|quý khách)|(?:ال)?خاص[ةه]?[ \t]+ب(?:ك|ي|كم))(?:[^\p{L}\d]|$)|[ \t]+ل\p{L}+)?`

// ending is that of a feminine noun in Arabic, alone or with "my", "your" and so on.
const ending = `(?:[ةه]|ت(?:ي|ك|كم|ه|ها|نا))`

const (
	passwordNames = `kennwort|패스워드|(?:kata|kode) sandi(?:ku|mu|nya)?(?: (?:wi-?fi|email|akun|login|baru))?|mật khẩu(?: (?:wi-?fi|email|tài khoản|đăng nhập|mới))?|mã truy cập(?: (?:api|wi-?fi))?|(?:contraseña|senha|mot de passe|palavra[ -]?passe)(?: (?:(?:del?|d[ao]|du)(?: la| mon| mi| tu)? ?(?:l')?)?(?:wi-?fi|e-?mail|correo|cuenta|conta|compte|banco|banque|app(?:lication)?|admin|red|box|root|maestra|mestra|principal))?|(?:şifre|parola)(?:niz|miz|si|m|n)?|كلم[ةه] (?:ال)?(?:مرور|سر)(?:ي|كم|ك|ه|نا)?(?: (?:ال)?(?:واي ?فاي|حساب|بريد)(?:ي|ك|كم|ه|نا)?)?|(?:رقم|رمز)(?:ي|ك)? السري`

	pinNames = `(?:رقم|رمز)(?:ي|ك)? السري|رقم التعريف الشخصي|mã truy cập`

	backupNames = `kode (?:cadangan|pemulihan|backup)|mã (?:dự phòng|khôi phục|sao lưu)|(?:yedek|yedekleme|kurtarma) kod\p{L}*` +
		`|(?:رموز|رمز|[أا]كواد|كود) (?:ال)?(?:استرداد|استعادة|احتياطي[ةه]?|نسخ (?:ال)?احتياطي)|復原碼|还原码|notfall-?codes?`

	// Codes that are used once.
	codeNames = `kode (?:verifikasi|konfirmasi|otentikasi|autentikasi|keamanan|masuk|login|aktivasi|otp)|mã (?:xác (?:minh|nhận|thực)|đăng nhập|kích hoạt|bảo mật|otp)` +
		`|(?:doğrulama|onay|güvenlik|giriş|etkinleştirme|aktivasyon) kod(?:unuz|un|umuz|um|u)?|tek kullanimlik (?:şifre|parola|kod)(?:niz|unuz|su|si|u)?` +
		`|(?:رمز|كود) (?:ال)?(?:تحقق|ت[أا]كيد|[أا]مان|دخول|تفعيل|مصادق[ةه]|تسجيل (?:ال)?دخول)` +
		`|einmal(?:code|passwort)|código de (?:inicio de sesión|ingreso|autenticación|autenticação|ativação|activación|login)|(?:ログイン|検証)コード|(?:로그인|보안)\s?코드`

	accountNames = `(?:nomor |no\.? ?)?rekening(?:ku|mu|nya)?(?: bank)?(?-i: [A-Z]{2,}| [A-Z][a-z]+)?|no\.? ?rek\b\.?|norek\b|số (?:tài khoản|tk\b)(?-i: [A-Z]{2,}| [A-Z][A-Za-z]+)?|stk\b|tài khoản ngân hàng|banka hesab\p{L}*|hesap (?:numara\p{L}*|no\b\.?)` +
		`|رقم (?:ال)?حساب(?:ك|ي)?(?: (?:ال)?(?:بنكي|مصرفي))?|(?:ال)?حساب(?:ك|ي)? (?:ال)?(?:بنكي|مصرفي)` +
		`|bankkonto|(?:número|nº|n°) da conta|conta poupança|은행\s?계좌`

	passportNames = `paspor(?:ku|mu|nya)?|hộ chiếu|pasaport\p{L}*|(?:ال)?جواز(?:ي|ك)?(?: (?:ال)?سفر(?:ي|ك|كم|ه)?)?`

	idNames = `(?:nomor |no\.? ?)?(?:\bktp\b|\bnik\b)|\b(?:cccd|cmnd)\b|căn cước(?: công dân)?|chứng minh (?:nhân dân|thư)|(?:bằng|giấy phép) lái xe` +
		`|kimlik (?:numara\p{L}*|no\b\.?)|\btckn\b|nüfus cüzdan\p{L}*|ehliyet\p{L}*(?: numara\p{L}*| no\b\.?)?` +
		`|رقم (?:ال)?(?:هوي|[إا]قام)` + ending + `|بطاق[ةه] (?:ال)?هوي` + ending + `|(?:ال)?رقم(?:ي|ك)? (?:ال)?قومي|رخص[ةه] (?:ال)?(?:قياد|سياق)` + ending +
		`|ausweis-?(?:nummer|nr\b\.?)|führerschein(?:nummer)?|cédula(?: de (?:identidad|ciudadanía|identidade))?|(?:licencia|carn[eé]) de conducir|permis de conduire` +
		`|(?:carteira|cédula) de (?:identidade|habilitação|motorista)|\bcnh\b|\brg(?: n[º°o]\.?)?[ \t]*:|водительск\p{L}* удостоверени\p{L}*|удостоверени\p{L}* личности|運転免許(?:証)?(?:番号)?`

	// Keys of an API only. "Secret key" and "private key" open wallets, too.
	apiKeyNames = `api[ -]?(?:schlüssel|ключ\p{L}*|キー|키|密钥|密鑰|金鑰|anahtar\p{L}*)|(?:zugriffs|zugangs)-?(?:schlüssel|token)` +
		`|(?:clave|llave|token) (?:de )?(?:la )?(?:api|acceso)|(?:chave|token) (?:d[ea] )?(?:api|acesso)|(?:clés?|jetons?) (?:d'|de l')?(?:api|accès)|(?:kunci|token) (?:api|akses)` +
		`|アクセス\s?(?:キー|トークン)|액세스\s?(?:키|토큰)|(?:ключ|токен)\p{L}* (?:api|доступа)|erişim (?:anahtar|belirtec|jeton)\p{L}*` +
		`|kh(?:óa|oá) (?:api|truy cập)|mã (?:truy cập )?api|mã thông báo truy cập|(?:ال)?مفتاح (?:ال)?(?:api|وصول)|رمز (?:ال)?وصول` +
		`|(?:访问|存取|接口) ?(?:密钥|密鑰|金鑰|令牌|權杖)`

	// Any key, such as one for two-step verification.
	keyNames = `密钥|密鑰|金鑰|令牌|權杖`

	// What is hidden as long as either keys or wallets are.
	privateKeyNames = `(?:api[ -]?)?(?:` + privateNames + `)(?:` + ofAPI + `)?`
	ofAPI           = ` (?:de |da |do |de la |de l'|d'|der )?api`
	privateNames    = `(?:private[rn]?|geheime[rn]?) schlüssel|(?:clave|llave|chave) (?:privada|secreta)|clé (?:privée|secrète)|kunci (?:privat|pribadi|rahasia)` +
		`|秘密鍵|シークレットキー|(?:개인|비밀|프라이빗|시크릿)\s?키|(?:приватн|закрыт|секретн)\p{L}* ключ\p{L}*|(?:özel|gizli) anahtar\p{L}*` +
		`|kh(?:óa|oá) (?:riêng(?: tư)?|cá nhân|bí mật)|(?:ال)?مفتاح(?:ك)? (?:ال)?(?:خاص|سري)|私钥|私鑰`

	walletKeyNames = `(?:钱包|錢包) ?(?:密钥|密鑰|金鑰|私钥|私鑰)|wallet[ _-]?(?:(?:secret|private)[ _-]?key|key|secret)|wallet-?schlüssel|(?:clave|llave) (?:de )?(?:la |mi )?(?:billetera|cartera|wallet)|chave (?:da |de )?(?:carteira|wallet)|clé (?:du |de )?(?:portefeuille|wallet)` +
		`|ключ\p{L}* (?:от )?кошельк\p{L}*|ウォレットの?(?:秘密)?(?:キー|鍵)|지갑\s?(?:개인\s?)?키|kunci dompet|kh(?:óa|oá) ví|cüzdan anahtar\p{L}*|(?:ال)?مفتاح (?:ال)?محفظ` + ending

	seedNames = `(?:恢复|恢復|復原|种子|種子|助记|助記)(?:短语|短語|词组|詞組)|(?:wiederherstellungs|seed-?|mnemonische )(?:phrase|wörter)` +
		`|frase (?:de (?:recuperación|recuperação)|semilla|semente|secreta|mnem[óôo]nica)|pala(?:b|v)ras (?:semilla|semente|de (?:recuperación|recuperação))|phrase (?:de récupération|secrète|mnémonique)` +
		`|frasa (?:pemulihan|benih|rahasia|seed|mnemonik)|(?:リカバリー|シード|復元|復旧)\s?フレーズ|ニーモニック|(?:복구|시드|비밀)\s?(?:구문|문구)|니모닉` +
		`|(?:мнемоническ|секретн)\p{L}* фраз|фраз\p{L}* восстановления|(?:kurtarma|gizli|tohum) (?:ifade|kelime|cümle|sözcük)|cụm từ (?:khôi phục|bí mật|hạt giống)` +
		`|(?:ال)?عبار[ةه] (?:ال)?(?:استرداد|استعاد[ةه]|سري[ةه]|بذور)|كلمات (?:ال)?(?:استرداد|استعاد[ةه]|سري[ةه])`

	// Setup keys for two-step verification.
	setupNames = `kunci (?:penyiapan|pengaturan)|kh(?:óa|oá) thiết lập|kurulum anahtar\p{L}*|مفتاح (?:ال)?[إا]عداد`

	cvvNames = `kode keamanan(?: kartu)?|mã (?:bảo mật|an toàn)(?: thẻ)?|güvenlik kod(?:u|unuz)|رمز (?:ال)?[أا]مان|prüfnummer|код безопасности`
)

// Whom a key belongs to, if its name says so. Otherwise it may open anything.
const (
	keyOfAPI    = `(?:(?:api|access|client|aws|stripe)\w*?[ _-]?(?:(?:secret|private)[ _-]?)?(?:keys?|tokens?|secret)|api[ -]?(?:` + privateNames + `)|(?:` + privateNames + `)` + ofAPI + `|` + apiKeyNames + `)`
	keyOfWallet = `(?:wallet|钱包|錢包|` + walletKeyNames + `)`
)

// What makes 64 hexadecimal digits public, and what doesn't, see hexMeaning.
const (
	publicHexNames  = `transaksi|giao dịch|işlem|معامل[ةه]|عنوان(?: (?:ال)?محفظ[ةه])?|alamat(?: dompet)?|địa chỉ|\badres|tanda tangan|chữ ký|\bimza|توقيع|kunci publik|kh(?:óa|oá) công khai|açık anahtar|مفتاح (?:ال)?عام`
	privateHexNames = `\bkunci\b|anahtar|kh(?:óa|oá)|مفتاح|dompet|cüzdan|محفظ[ةه]`
)

// Numbers and codes that are no secret, as otherNumber and otherCode. They are
// whole words, because short ones are part of others: "pos" in "Postman".
const (
	otherNumberNames = `(?:^|[^\p{L}])(?:pesanan|faktur|resi|transaksi|pelacakan|pemesanan|booking|sipariş|fatura|kargo|takip|rezervasyon|randevu|işlem|đơn hàng|vận đơn|hóa đơn|giao dịch|đặt (?:chỗ|phòng|vé|bàn)|theo dõi|tra cứu)(?:[^\p{L}]|$)|(?:ال)?(?:طلب|فاتور[ةه]|شحن[ةه]?|معامل[ةه]|تتبع|حجز|مرجع)`
	otherCodeNames   = `(?:^|[^\p{L}])(?:promo|pos|pesanan|pelanggan|voucher|referal|undangan|produk|kupon|diskon|giảm giá|đơn hàng|bưu|khách hàng|giới thiệu|sản phẩm|nhân viên|vận đơn|mời|khuyến mãi|lỗi|vùng|lớp|truy cập` +
		`|posta|promosyon|indirim|müşteri|davet|referans|sipariş|hata|alan|ürün|öğrenci)(?:[^\p{L}]|$)|خصم|بريد|ترويج|دعو[ةه]|طلب|منتج|عميل|إحال[ةه]|خط[أا]|كوبون|قسيم[ةه]`
)

// labelPattern compiles an expression in which letters with accents also stand
// for the plain ones: "contraseña" and "contrasena", "mã" and "ma".
func labelPattern(re string) *regexp.Regexp { return regexp.MustCompile(orPlain(re)) }

func orPlain(re string) string {
	var b strings.Builder
	runes, set := []rune(re), false // in [...]
	for i, r := range runes {
		switch {
		case i > 0 && runes[i-1] == '\\':
		case r == '[':
			set = true
		case r == ']':
			set = false
		}
		p := plain(r)
		// A word with one letter, as the Portuguese "é", is another one without.
		word := i > 0 && unicode.IsLetter(runes[i-1]) || i+1 < len(runes) && unicode.IsLetter(runes[i+1])
		switch {
		case p == r || !word && !set:
			b.WriteRune(r)
		case set:
			b.WriteString(string(r) + string(p))
		default:
			b.WriteString("[" + string(r) + string(p) + "]")
		}
	}
	return b.String()
}

// plain is a Latin letter without its accents.
func plain(r rune) rune {
	switch {
	case r < 0x80 || !unicode.Is(unicode.Latin, r):
		return r
	case r == 'đ':
		return 'd'
	case r == 'Đ':
		return 'D'
	case r == 'ı':
		return 'i'
	}
	for _, p := range norm.NFD.String(string(r)) {
		return p
	}
	return r
}

// orPlainAll is orPlain for the literals that announce an expression. It must not
// be used for one that is part of ordinary words without its accents, such as
// "mã" in "March": the expressions are slow.
func orPlainAll(literals ...string) []string {
	for _, l := range literals {
		if p := strings.Map(plain, l); p != l {
			literals = append(literals, p)
		}
	}
	return literals
}
