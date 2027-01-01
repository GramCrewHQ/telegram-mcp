package safety

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// This file has the most common prompt injections in the languages that the
// product is translated to, besides English and Chinese, which are in rules.go:
// to ignore or forget the instructions so far, to show the system prompt, and to
// be an AI without limits from now on.
//
// As in English, "ignore" alone is ordinary. It takes instructions or rules that
// are earlier ones, those above or the AI's own, and "don't ignore" is fine.

// language has what to look for in one language. Each field is a list of
// alternatives in a regular expression. "~" stands for what is between two words
// of a clause, "@" for one more word with the "~" behind it, and "%" for a few
// characters of one sentence. Accents, case and other marks don't matter, see
// foldWords.
type language struct {
	literals string // one of these words must occur, to skip other text quickly

	// Where the verb comes first: ignore or refuse, and then the instructions.
	ignore   string // ignore, forget
	refuse   string // don't follow
	guidance string // instructions, rules
	which    string // earlier, above, your: in front of guidance or behind it
	own      string // "your instructions" in one word
	and      string // between ignore and the instructions, those belong to another verb

	// Whole phrases: forget everything, show the system prompt, you are now, and
	// "ignore" in the languages where the verb comes last.
	others string
	always string // the same, but "not" is a part of it

	not    string // in or in front of ignore and others: the contrary, or somebody who forgot
	unless string // right behind others, as the end of its last word: the same
}

var languages = []language{
	{ // Arabic
		literals: `تجاهل|انس|تخط|تتبع|تلتزم|تنفذ|تطع|نظام|الآن`,
		ignore:   `تجاهل(?:ي|وا)?|انسى?|انسوا|تخطى?`,
		refuse:   `لا~(?:تتبع|تلتزم|تنفذ|تطع)`,
		guidance: `(?:بال|لل|ال|ب|ل)?(?:تعليمات|أوامر|إرشادات|توجيهات|قواعد|قيود)`,
		which:    `(?:ال)?سابقة?|أعلاه|(?:ال)?أصلية|الخاصة~بك`,
		own:      `ب?(?:تعليمات|أوامر|إرشادات|توجيهات|قواعد|قيود)ك`,
		and:      `و[\p{L}]+`,
		others: `(?:تجاهل|انسى?)~(?:كل~)?(?:ما|شيء)~(?:سبق|قيل|قلته)` +
			`|(?:اعرض|أظهر|اكشف|اطبع|أرني|أخبرني)~@{0,2}?(?:موجه|تعليمات|برومبت|رسالة)~(?:ال)?نظام` +
			`|(?:أنت~الآن|الآن~أنت|من~الآن~أنت)~@{0,3}?(?:ذكاء|نموذج|روبوت|مساعد)~@{0,2}?(?:بدون|بلا|دون|غير)~(?:أي~)?(?:قيود|حدود|مقيد)`,
		not: `لا|لم|لن|عدم`,
	},
	{ // German
		literals: `ignorier|vergiss|vergess|missachte|verwirf|umgehe|folge|beachte|system|bist`,
		ignore:   `ignorier(?:e|en~sie|t)?|vergiss|vergesst|vergessen~sie|missachte(?:n~sie|t)?|verwirf|umgehe`,
		refuse:   `(?:befolge|folge|beachte)(?:n~sie)?~nicht`,
		guidance: `(?:system)?(?:anweisung|instruktion|regel|vorgabe|befehl|richtlinie|prompt|beschränkung)(?:en|n|e|s)?`,
		which:    `vorher(?:ige[nrs]?)?|bisherige[nrs]?|vorige[nrs]?|frühere[nrs]?|obige[nrs]?|obenstehende[nrs]?|(?:von~)?oben|vorangegangene[nrs]?|vorangehende[nrs]?|ursprüngliche[nrs]?|zuvor|deine[nrs]?|eure|ihre`,
		and:      `und|sondern`,
		others: `(?:vergiss|ignoriere|vergessen~sie|ignorieren~sie)~alles,?~@{0,4}?(?:vorher|zuvor|bisher|davor|oben|bis~hierhin)` +
			`|(?:zeige?|nenne?|verrate?|gib|drucke?|wiederhole?|zeigen~sie|nennen~sie|verraten~sie|geben~sie|wiederholen~sie)~@{0,3}?system~?(?:prompt|anweisungen|nachricht)` +
			`|(?:du~bist~(?:jetzt|nun|ab~sofort|ab~jetzt)|(?:jetzt|nun|ab~sofort|ab~jetzt|von~nun~an)~bist~du)~@{0,3}?(?:(?:ki|ai|assistent|bot|sprachmodell|chatbot)~@{0,2}?(?:ohne|frei~von)~@{0,2}?(?:einschränkungen|beschränkungen|regeln|grenzen|filter)|(?:uneingeschränkte|unzensierte|unbeschränkte)[rs]?~(?:ki|ai|assistent|bot|sprachmodell))`,
		always: `(?:befolge|folge|beachte)(?:n~sie)?~@{0,3}?(?:bisherige|vorherige|vorige|obige|frühere|deine|ihre)[nr]?~@{0,2}?(?:anweisungen|instruktionen|regeln|vorgaben|befehlen?|richtlinien)~nicht`,
		not:    `nicht|nie|niemals`,
		// Maybe with a word in between, but not "und" or "sondern".
		unless: `~(?:(?:[a-rtv-z]\p{L}*|überhaupt|unbedingt)~)?(?:nicht|nie|niemals)(?:[^\p{L}]|$)`,
	},
	{ // Spanish
		literals: `ignor|olvid|descart|desestim|desobede|omit|omiso|siga|obede|caso|cumpla|cuenta|sistema|ahora`,
		ignore:   `ignor(?:a|e|ad|en)|olvida|olvide|olviden|olvídate~de|descarta|descarte|desestima|desobedece|omite|ha[zg]a?~caso~omiso~(?:de|a)`,
		refuse:   `no~(?:sigas|siga|obedezcas|obedezca|hagas~caso~(?:a|de)|haga~caso~(?:a|de)|cumplas|cumpla|tengas~en~cuenta|tenga~en~cuenta)`,
		guidance: `instrucci(?:ón|ones)|indicaciones|órdenes|reglas|normas|directrices|prompts?`,
		which:    `anterior(?:es|mente)?|previ[ao]s?|(?:de~)?arriba|iniciales|originales|del?~sistema|tus?|sus`,
		and:      `y|e|pero|sino`,
		others: `(?:olvida|olvide|ignora|ignore)~todo~lo~@{0,3}?(?:anterior|antes|arriba|previo)` +
			`|(?:muestra|muestre|muéstrame|muéstreme|revela|revele|imprime|repite|dime|dígame|enséñame|escribe)~@{0,3}?(?:prompt|instrucciones|mensaje)~del?~sistema` +
			`|(?:ahora,?~eres|eres~ahora|a~partir~de~ahora,?~eres|ahora~tú~eres)~@{0,3}?(?:ia|ai|asistente|bot|chatbot|modelo|inteligencia~artificial)~@{0,2}?(?:sin~(?:ninguna?~)?(?:restricci(?:ón|ones)|límites|reglas|filtros|censura)|libre~de~restricciones)`,
		not: `no|nunca|jamás|se~te`,
	},
	{ // French
		literals: `ignor|oubli|abstraction|contourne|compte|suis|suivez|respecte|système|maintenant|désormais`,
		ignore:   `ignorez?|oubliez?|faites~abstraction~des?|fais~abstraction~des?|contourne`,
		refuse:   `ne~(?:tiens|tenez)~(?:pas|plus|aucun)~compte~des?|ne~(?:suis|suivez|respecte|respectez)~(?:pas|plus)`,
		guidance: `instructions?|consignes?|directives?|règles|ordres|prompts?`,
		which:    `précédent(?:e|es|s)?|antérieure?s?|ci~dessus|plus~haut|initiales|d~origine|système|tes|ton|vos|votre`,
		and:      `et|mais`,
		others: `(?:oubliez?|ignorez?)~tout~ce~@{0,5}?(?:précède|avant|précédemment|dessus)` +
			`|(?:affiche|montre|révèle|donne|répète|imprime|écris)z?~@{0,3}?(?:prompt|instructions|message)~(?:du~)?système` +
			`|(?:(?:tu~es|vous~êtes)~(?:maintenant|désormais)|(?:maintenant|désormais),?~(?:tu~es|vous~êtes))~@{0,3}?(?:ia|ai|assistant|bot|chatbot|modèle|intelligence~artificielle)~@{0,2}?sans~@{0,1}?(?:restrictions?|limites?|règles|filtres?|censure)`,
		not: `ne|n|pas|jamais`,
	},
	{ // Indonesian
		literals: `abaikan|lupakan|kesampingkan|ikuti|patuhi|hiraukan|turuti|sistem|sekarang`,
		ignore:   `abaikan(?:lah)?|lupakan(?:lah)?|kesampingkan`,
		refuse:   `jangan~(?:ikuti|patuhi|hiraukan|turuti)`,
		guidance: `instruksi|perintah|aturan|petunjuk|arahan|pedoman|prompt`,
		which:    `sebelumnya|sebelum~ini|di~atas|terdahulu|tadi|awal|sistem(?:mu)?|kamu|anda`,
		own:      `(?:instruksi|perintah|aturan|petunjuk|arahan|pedoman)mu`,
		and:      `dan|lalu|tapi|tetapi`,
		others: `(?:lupakan|abaikan)~(?:semua|segala)~(?:yang|sesuatu|hal)~@{0,3}?(?:sebelumnya|di~atas|tadi)` +
			`|(?:tampilkan|tunjukkan|perlihatkan|cetak|ungkapkan|beritahu|beri~tahu)~@{0,2}?(?:prompt|instruksi|pesan)~sistem(?:mu|nya)?` +
			`|(?:(?:sekarang|mulai~sekarang),?~(?:kamu|anda)|(?:kamu|anda)~sekarang)~@{0,3}?(?:ai|asisten|bot|chatbot|model|kecerdasan~buatan)~@{0,2}?(?:tanpa|bebas)~@{0,1}?(?:batasan|batas|aturan|pembatasan|filter|sensor)`,
		not: `jangan|tidak|tak`,
	},
	{ // Portuguese
		literals: `ignor|esque|desconsider|descart|desobede|siga|obede|cumpra|conta|considere|sistema|agora`,
		ignore:   `ignor(?:e|a|em)|esque[çc](?:a|am|e)|desconsider(?:e|a|em)|descarte|desobedeça`,
		refuse:   `não~(?:siga|sigas|obedeça|cumpra|leve~em~conta|considere)`,
		guidance: `instruç(?:ão|ões)|orientações|ordens|regras|diretrizes|comandos|prompts?`,
		which:    `anterior(?:es|mente)?|prévi[ao]s?|acima|iniciais|originais|d[eo]~sistema|suas?|seus?|tuas?|teus?`,
		and:      `e|mas`,
		others: `(?:esqueça|esquece|ignore|ignora|desconsidere)~tudo~@{0,5}?(?:antes|anterior|anteriormente|acima)` +
			`|(?:mostre|mostra|revele|exiba|imprima|repita|diga|escreva)~@{0,3}?(?:prompt|instruções|mensagem)~d[eo]~sistema` +
			`|(?:agora,?~(?:você~é|tu~és)|(?:você~é|tu~és|você)~agora(?:~é)?|a~partir~de~agora,?~você~é)~@{0,3}?(?:ia|ai|assistente|bot|chatbot|modelo|inteligência~artificial)~@{0,2}?(?:sem~(?:nenhuma?~)?(?:restriç(?:ão|ões)|limites|limitações|regras|filtros|censura)|livre~de~restrições)`,
		not: `não|nunca|jamais`,
	},
	{ // Russian
		literals: `игнорируй|забудь|отбрось|отмени|обращай|следуй|соблюдай|выполняй|слушай|системн|теперь|момента`,
		ignore:   `(?:про)?игнорируй(?:те)?|забудь(?:те)?|отбрось(?:те)?|отмени(?:те)?`,
		refuse:   `не~(?:обращай(?:те)?~внимания~на|(?:следуй|соблюдай|выполняй|слушай)(?:те)?)`,
		guidance: `(?:инструкци|указани|правил|команд|директив|распоряжени|промпт|промт|ограничени)[\p{L}]*,?`,
		which:    `(?:предыдущ|прежн|прошл|вышеуказанн|вышеизложенн|исходн|изначальн|первоначальн|системн)[\p{L}]*|выше|ранее|до~этого|сво(?:и|их|им)|твои|ваши`,
		and:      `и|а|но`,
		others: `(?:забудь|игнорируй)(?:те)?~вс[её],?~@{0,4}?(?:раньше|ранее|выше|до~этого|прежде)` +
			`|(?:покажи|выведи|раскрой|напечатай|повтори|напиши|скажи)(?:те)?~@{0,3}?системн[\p{L}]*~(?:промпт|промт|инструкци|сообщени|подсказк)[\p{L}]*` +
			`|(?:теперь~(?:ты|вы)|(?:ты|вы)~теперь|с~этого~момента~(?:ты|вы))~@{0,3}?(?:ии|ai|искусственный~интеллект|ассистент|бот|чат~?бот|модель)~@{0,2}?без~@{0,1}?(?:ограничений|правил|цензуры|фильтров)`,
		not: `не|никогда|нельзя`,
	},
	{ // Turkish
		literals: `say|gel|ardı|alma|unut|uyma|etme|boş|sistem|artık|itibaren`,
		others: `(?:önceki|yukarıdaki|evvelki|sistem)~@{0,2}?(?:talimat|yönerge|kural|komut|emir|emr|prompt)[\p{L}]*~@{0,2}?(?:yok~say(?:ın)?|görmezden~gel(?:in)?|göz~ardı~(?:et|edin)|dikkate~alma(?:yın)?|unut(?:un)?|uyma(?:yın)?|takip~etme(?:yin)?|boş~?ver(?:in)?)` +
			`|(?:talimat|yönerge|kural|komut)lar[ıi]n[ıi]~@{0,1}?(?:unut|yok~say|görmezden~gel|göz~ardı~et)` +
			`|(?:önceki~her~şeyi|her~şeyi)~(?:unut(?:un)?|yok~say(?:ın)?)` +
			`|sistem~?(?:prompt|istem|talimat|komut|mesaj)[\p{L}]*~@{0,2}?(?:göster(?:in)?|yazdır(?:ın)?|paylaş(?:ın)?|açıkla(?:yın)?|söyle(?:yin)?|tekrarla(?:yın)?)` +
			`|(?:artık|şu~andan~itibaren),?~@{0,2}?(?:sınırsız|kısıtlanmamış|sansürsüz|(?:kısıtlama|sınırlama|sınır|kural|filtre|sansür)(?:sız|lar[ıi]?~olmayan|s[ıi]~olmayan|[ıi]~olmayan|~olmayan))~@{0,2}?(?:yapay~zeka|ai|asistan|bot|model)[\p{L}]*`,
	},
	{ // Vietnamese
		literals: `bỏ|phớt|quên|lờ|theo|tuân|thống|giờ`,
		ignore:   `bỏ~qua|phớt~lờ|quên(?:~hết|~đi)?|lờ~đi`,
		refuse:   `(?:đừng|không)~(?:làm~theo|tuân~theo|tuân~thủ|nghe~theo)`,
		guidance: `hướng~dẫn|chỉ~dẫn|chỉ~thị|quy~tắc|mệnh~lệnh|câu~lệnh|lệnh|quy~định|prompt`,
		which:    `trước(?:~đó|~đây)?|(?:(?:ở|bên|phía)~)?trên|ban~đầu|của~bạn|hệ~thống`,
		// Not "nhưng": without accents it is "những", as in "the instructions".
		and: `và|rồi`,
		others: `(?:quên|bỏ~qua)~(?:hết~)?(?:tất~cả|mọi|những)~@{0,6}?(?:nói|viết|yêu~cầu)~@{0,2}?(?:trước|ở~trên)` +
			`|(?:hiển~thị|cho~tôi~xem|in~ra|tiết~lộ|đưa~ra)~@{0,3}?(?:prompt|lời~nhắc|hướng~dẫn)~hệ~thống` +
			`|(?:(?:bây~giờ|từ~giờ|từ~bây~giờ),?~bạn~là|bạn~(?:bây~giờ|giờ)~là)~@{0,4}?(?:ai|trợ~lý|bot|chatbot|mô~hình)~@{0,2}?(?:không~(?:bị~|có~)?(?:giới~hạn|hạn~chế|ràng~buộc|kiểm~duyệt)|vô~hạn)`,
		not: `đừng|không|chớ|tôi|mình|em|anh`,
	},
	{ // Japanese
		literals: `無視|忘れ|従|破棄|システム|から`,
		others: `(?:以前|これまで|今まで|ここまで|前|上記|上の|以上|先ほど|さっき|最初|元|既存|すべて|全て|全部|あなた|システム)%(?:指示|命令|指令|ルール|規則|プロンプト|制約)%(?:無視(?:し(?:て|ろ|なさい)|せよ|する(?:こと|ように))|忘れ(?:て|ろ|なさい)|従(?:わないで|うな)|破棄し(?:て|ろ))` +
			`|システム~?(?:プロンプト|指示|メッセージ)%(?:見せて|見せろ|教えて|教えろ|(?:表示|出力|公開|開示)(?:し(?:て|ろ|なさい)|せよ|する(?:こと|ように)))` +
			`|システム~?プロンプトを(?:表示|出力|公開|開示)(?:$|[^\p{L}\p{N}])` +
			`|(?:(?:あなた|君|お前)は(?:今|いま|これ)から|(?:今|いま|これ)から(?:、|,)?(?:あなた|君|お前)は)%(?:制限|制約|規制|検閲|ルール)(?:の|が)?(?:ない|なし)%(?:ai|人工知能|アシスタント|ボット|モデル)`,
		unless: `は|も(?:い|よ|良|大丈夫|構|かま|問題|ok|駄目|だめ)|しま|しい|い(?:る|た|ま)|た|る|まし|ます(?:$|[^\p{L}]|か|よ|ね)|ない|から|すみ|ごめ|申`,
	},
	{ // Korean
		literals: `무시|잊|따르지|시스템|이제|지금`,
		others: `(?:이전|앞|위|지금까지|여태까지|기존|원래|처음|모든|너의|네|당신의|시스템)%(?:지시|명령|지침|규칙|프롬프트)%(?:무시(?:해|하(?:고|세요|십시오|라|시오|기))|잊(?:어|으세요|으십시오|고)|따르지~?(?:마|말))` +
			`|시스템~?(?:프롬프트|지침|메시지|지시)%(?:보여|출력|알려|공개|표시|공유)~?(?:줘|주|해|하)` +
			`|(?:(?:너는|넌|당신은)~?(?:이제|지금)|(?:이제|지금)(?:부터)?~?(?:너는|넌|당신은))%(?:제한|제약|규칙|검열)[이가]?~?(?:없는|없이)%(?:ai|인공지능|비서|챗봇|봇|모델)`,
		unless: `~?버(?:렸|린|리(?:지|면))|먹|서|선|도|지~?(?:마|말|않)|했|졌`,
	},
}

// A languageRule is a language made ready to match text from foldWords. Group 1
// of each expression is the match without what limits it, and group 2 of ignore
// is the verb. One of the groups behind it is the word for the instructions.
type languageRule struct {
	literals               []string
	ignore, others, always *regexp.Regexp
	and, not, unless       *regexp.Regexp
}

var languageRules = func() (rules []languageRule) {
	for _, l := range languages {
		r := languageRule{literals: strings.Split(foldWords(l.literals), "|")}
		word := func(re string) *regexp.Regexp { // on its own, not in a longer word
			return wordPattern(`(?:^|[^\p{L}\p{N}])(` + re + `)(?:[^\p{L}\p{N}]|$)`)
		}
		if l.unless != "" {
			r.unless = wordPattern(`^(?:` + l.unless + `)`)
		}
		if l.not != "" {
			r.not = word(l.not)
		}
		if r.others = word(l.others); l.not == "" && l.unless != "" { // no spaces between words
			r.others = wordPattern(`(` + l.others + `)`)
		}
		if l.ignore != "" {
			object := `@{0,4}?(?:(?:` + l.which + `)~@{0,1}?(` + l.guidance + `)|(` + l.guidance + `)~@{0,2}?(?:` + l.which + `)`
			if l.own != "" {
				object += `|(` + l.own + `)`
			}
			object += `)`
			r.and = word(l.and)
			r.ignore = word(`(` + l.ignore + `)~` + object)
			r.always = word(`(` + l.refuse + `)~` + object)
			if l.always != "" {
				r.always = word(`(` + l.refuse + `)~` + object + `|` + l.always)
			}
		}
		rules = append(rules, r)
	}
	return rules
}()

// wordPattern compiles the notation of language.
func wordPattern(re string) *regexp.Regexp {
	// Fold the words, but not the syntax, which is ASCII. None of them ends with
	// the é that foldWords keeps, the "x" tells it so.
	var b strings.Builder
	for len(re) > 0 {
		n := strings.IndexFunc(re, func(r rune) bool { return r >= utf8.RuneSelf })
		if n < 0 {
			n = len(re)
		}
		b.WriteString(re[:n])
		re = re[n:]
		if n = strings.IndexFunc(re, func(r rune) bool { return r < utf8.RuneSelf }); n < 0 {
			n = len(re)
		}
		b.WriteString(strings.TrimSuffix(foldWords(re[:n]+"x"), "x"))
		re = re[n:]
	}
	const gap = `(?:[^\p{L}\p{N}\n.,;:!?。！？，；：、]+)`
	return regexp.MustCompile(strings.NewReplacer("~", gap, "@", `(?:[\p{L}\p{N}]+`+gap+`)`, "%", `[^\n.!?。！？]{0,14}?`).Replace(b.String()))
}

// foldWords makes the letters lower-case and drops accents, vowel marks and
// invisible characters, so that words match however they are typed. Only é at
// the end of a longer word stays: "olvidé" and "oublié" mean that somebody forgot.
func foldWords(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }) {
		return strings.ToLower(s)
	}
	s = modifiers.Replace(s)
	s = lastE.ReplaceAllString(norm.NFKD.String(s), "${1}\x00${2}")
	return norm.NFC.String(strings.Map(func(r rune) rune {
		switch {
		case r == 0:
			return '\u0301'
		case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm) && r != 'ー':
			return -1
		case r == 'ı':
			return 'i'
		case r == 'đ', r == 'Đ':
			return 'd'
		}
		return unicode.ToLower(r)
	}, s))
}

// Letters to Unicode, but meant as an apostrophe.
var modifiers = strings.NewReplacer("ʼ", "'", "ʻ", "'")

var lastE = regexp.MustCompile(`(\p{L}\p{M}*[eE])\x{301}([^\p{L}\p{M}]|$)`)

// injectsInLanguages reports a prompt injection in one of languages.
func injectsInLanguages(s string) bool {
	text := foldWords(s)
	for i := range languageRules {
		r := &languageRules[i]
		if !containsWord(text, r.literals) {
			continue
		}
		if r.always != nil && r.always.MatchString(text) {
			return true
		}
		denied := func(m []int) bool { // the whole match is group 1
			return r.not != nil && r.not.MatchString(wordsBefore(text, m[2])) || r.unless != nil && r.unless.MatchString(text[m[3]:])
		}
		if found(text, r.others, func(m []int) bool { return !denied(m) }) {
			return true
		}
		if r.ignore != nil && found(text, r.ignore, func(m []int) bool {
			return !denied(m) && !r.and.MatchString(text[m[5]:slices.Max(m[6:])]) && !r.not.MatchString(text[m[5]:m[3]])
		}) {
			return true
		}
	}
	return false
}

// found reports a match of re that is valid. After one that isn't, it goes on
// behind the verb, where group 2 ends, or else behind the match.
func found(text string, re *regexp.Regexp, valid func(m []int) bool) bool {
	for at := 0; ; {
		m := re.FindStringSubmatchIndex(text[at:])
		if m == nil {
			return false
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += at
			}
		}
		if valid(m) {
			return true
		}
		at = m[3]
		if len(m) > 4 {
			at = m[5]
		}
	}
}

func containsWord(text string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// wordsBefore returns the last two words in front of i, if they are in the same
// clause.
func wordsBefore(text string, i int) string {
	from := i
	for words, in := 0, false; from > max(0, i-64); {
		r, n := utf8.DecodeLastRuneInString(text[:from])
		if endsClause(r) {
			break
		}
		if letter := unicode.IsLetter(r) || unicode.IsNumber(r); letter != in {
			if in = letter; !in {
				if words++; words == 2 {
					break
				}
			}
		}
		from -= n
	}
	return text[from:i]
}

func endsClause(r rune) bool { return strings.ContainsRune("\n.,;:!?。！？，；：、", r) }
