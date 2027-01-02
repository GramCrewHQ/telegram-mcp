package safety

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// This file finds what opens a crypto wallet: seed phrases and private keys.
// Most prove themselves with a checksum and need no words around them.

// The English word list of BIP-39, unchanged, from
// https://github.com/bitcoin/bips/blob/master/bip-0039/english.txt
// (MIT license, by Marek Palatinus, Pavol Rusnak, Aaron Voisine and Sean Bowe).
//
//go:embed bip39.txt
var bip39 string

// seedWords maps each word to its number.
var seedWords = func() map[string]uint16 {
	m := make(map[string]uint16, 2048)
	for i, w := range strings.Fields(bip39) {
		m[w] = uint16(i)
	}
	return m
}()

// seedSpans finds seed phrases. Twelve words of the list in a row are rare in
// prose, which needs words such as "the", "and" and "is", and the checksum rules
// out 15 of 16 that occur.
func seedSpans(text string) []span {
	var found []span
	var at []span // the words of the list in a row, and their numbers
	var numbers []uint16
	flush := func() {
		// Wallets for TON use a checksum of their own, and Algorand has 25 words.
		// Nobody writes so many words of the list in a row by chance.
		if len(at) >= 24 && distinct(numbers) > len(at)*3/4 {
			found = append(found, span{at[0].start, at[len(at)-1].end})
			at, numbers = at[:0], numbers[:0]
			return
		}
		for i := range at {
			for n := 24; n >= 12; n -= 3 {
				if i+n <= len(at) && validSeed(numbers[i:i+n]) && (n == len(at) || !allSame(numbers[i:i+n])) {
					found = append(found, span{at[i].start, at[i+n-1].end})
					break
				}
			}
		}
		at, numbers = at[:0], numbers[:0]
	}
	var low [8]byte // the longest word of the list has 8 letters
	for i := 0; i < len(text); {
		if !isLetter(rune(text[i])) {
			i++
			continue
		}
		start := i
		for ; i < len(text) && isLetter(rune(text[i])); i++ {
			if i-start < len(low) {
				low[i-start] = text[i] | 0x20
			}
		}
		number, ok := uint16(0), false
		if i-start <= len(low) {
			number, ok = seedWords[string(low[:i-start])]
		}
		if !ok {
			flush()
			continue
		}
		if len(at) > 0 && !betweenSeedWords(text[at[len(at)-1].end:start]) {
			flush()
		}
		at, numbers = append(at, span{start, i}), append(numbers, number)
	}
	flush()
	return found
}

// betweenSeedWords: white space, punctuation and the number of the next word,
// but nothing that only code has.
func betweenSeedWords(gap string) bool {
	if len(gap) > 256 {
		return false
	}
	gap = escapedQuotes.Replace(gap)
	if gap == "" || len(gap) > 64 || strings.ContainsAny(gap, "=<>{}\\;&$%!?@+") {
		return false
	}
	digits := 0
	for _, r := range gap {
		if isDigit(r) {
			digits++
		} else if isWordRune(r) {
			return false
		}
	}
	return digits <= 2
}

// escapedQuotes are those of an array in a string of JSON.
var escapedQuotes = strings.NewReplacer(`\\\"`, `"`, `\"`, `"`)

func distinct(numbers []uint16) int {
	seen := map[uint16]bool{}
	for _, n := range numbers {
		seen[n] = true
	}
	return len(seen)
}

// allSame: one word again and again, as in "buy buy buy". The longer that goes
// on, the more often a part of it passes the checksum.
func allSame(numbers []uint16) bool {
	return !slices.ContainsFunc(numbers, func(n uint16) bool { return n != numbers[0] })
}

// validSeed checks the last bits of a phrase, which are the first of the
// SHA-256 of the others.
func validSeed(numbers []uint16) bool {
	var bits [33]byte // 24 words of 11 bits
	for i, n := range numbers {
		for b := range 11 {
			if n>>(10-b)&1 == 1 {
				bits[(i*11+b)/8] |= 0x80 >> ((i*11 + b) % 8)
			}
		}
	}
	check := len(numbers) / 3
	entropy := check * 4
	sum := sha256.Sum256(bits[:entropy])
	return bits[entropy]>>(8-check) == sum[0]>>(8-check)
}

// walletKeySpans finds private keys that prove themselves, by a checksum or by
// the public key that follows them. Keys with a prefix of their own are in
// keyShapes.
func walletKeySpans(text string) []span {
	var found []span
	for i := 0; i < len(text); i++ {
		start := i
		for i < len(text) && (isDigit(rune(text[i])) || isLetter(rune(text[i]))) {
			i++
		}
		if i > start && isWalletKey(text[start:i]) {
			found = append(found, span{start, i})
		}
	}
	if len(text) > 128 && strings.Contains(text, "[") {
		for _, m := range byteArray.FindAllStringIndex(text, -1) { // how Solana's own tools write a key
			var key []byte
			for _, n := range digitsOnly.FindAllString(text[m[0]:m[1]], 65) {
				b, err := strconv.ParseUint(n, 10, 8)
				if err != nil {
					break
				}
				key = append(key, byte(b))
			}
			if isKeyPair(key) {
				found = append(found, span{m[0], m[1]})
			}
		}
	}
	return found
}

var digitsOnly = regexp.MustCompile(`\d+`)

func isWalletKey(s string) bool {
	switch n := len(s); {
	case n >= 28 && n <= 31 && s[0] == 's': // XRP: a seed, maybe for ed25519
		b := base58Check(s, rippleBase58)
		return len(b) == 17 && b[0] == 0x21 || len(b) == 19 && string(b[:3]) == "\x01\xe1\x4b"
	case n == 56 && s[0] == 'S': // Stellar
		b, err := base32.StdEncoding.DecodeString(s)
		return err == nil && b[0] == 18<<3 && crc16(b[:33]) == binary.LittleEndian.Uint16(b[33:])
	case n >= 51 && n <= 52, n == 58 && s[0] == '6', n >= 110 && n <= 112:
		return isPrivateKey(base58Check(s, base58))
	case n >= 86 && n <= 88: // Solana, NEAR
		return isKeyPair(base58Decode(s, base58))
	case n == 130 && s[1]|0x20 == 'x':
		return isWalletKey(s[2:])
	case n == 128:
		b, err := hex.DecodeString(s)
		return err == nil && isKeyPair(b)
	}
	return false
}

// isPrivateKey tells private keys in Base58Check from addresses and public keys
// by their layout: WIF, as Bitcoin, Litecoin, Dogecoin and others write a key,
// BIP-38 and extended keys (xprv, yprv, zprv, tprv).
func isPrivateKey(b []byte) bool {
	switch len(b) {
	case 33: // version, key
		return b[0] >= 0x80
	case 34: // version, key, 1 for a compressed public key
		return b[0] >= 0x80 && b[33] == 1
	case 39: // encrypted with a passphrase
		return b[0] == 1 && (b[1] == 0x42 || b[1] == 0x43)
	case 78: // an extended key; a public one has 2 or 3 here
		return b[45] == 0
	}
	return false
}

// isKeyPair reports an ed25519 seed with its public key behind it. A signature
// is as long, but its halves don't belong together.
func isKeyPair(b []byte) bool {
	return len(b) == ed25519.PrivateKeySize && bytes.Equal(ed25519.NewKeyFromSeed(b[:ed25519.SeedSize]), b)
}

// crc16 is CRC-16/XMODEM.
func crc16(b []byte) uint16 {
	var crc uint16
	for _, c := range b {
		crc ^= uint16(c) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

const (
	base58       = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	rippleBase58 = "rpshnaf39wBUDNEGHJKLM4PQRST7VWXYZ2bcdeCg65jkm8oFqi1tuvAxyz"
)

// base58Decode decodes up to 112 characters, or returns nil.
func base58Decode(s, alphabet string) []byte {
	var buf [84]byte
	first := len(buf)
	for i := range len(s) {
		carry := strings.IndexByte(alphabet, s[i])
		if carry < 0 {
			return nil
		}
		for k := len(buf) - 1; k >= first || carry > 0; k-- {
			if k < 0 {
				return nil
			}
			carry += int(buf[k]) * 58
			buf[k] = byte(carry)
			carry >>= 8
			first = min(first, k)
		}
	}
	zeros := len(s) - len(strings.TrimLeft(s, alphabet[:1])) // each is a zero byte
	return buf[max(0, first-zeros):]
}

// base58Check decodes s and returns it without its checksum, or nil if that is
// wrong.
func base58Check(s, alphabet string) []byte {
	b := base58Decode(s, alphabet)
	if len(b) < 4 {
		return nil
	}
	b, check := b[:len(b)-4], b[len(b)-4:]
	sum := sha256.Sum256(b)
	sum = sha256.Sum256(sum[:])
	if string(sum[:4]) != string(check) {
		return nil
	}
	return b
}

// What the words around 64 hexadecimal digits make of them.
var (
	hexMeaning = labelPattern(`(?i)((?:\b|_)(?:\w*tx(?:n|id|s|ids)?|txn?(?:[_-]\w+|(?-i:[A-Z]\w*))|transac\p{L}*|transaktion\p{L}*|\w*hash(?:es)?|commits?|sha-?\d*(?:sums?)?|digest|checksums?|integrity|signatures?|sig|(?:merkle|state)[ _-]?root|pub(?:lic)?[ _-]?keys?|refs|blocks?(?:\b|_)[\s:=#\d,("'\[]*$|(?:nonce|address\p{L}*|contract|object|package|event|topic\d?|_?id)(?:\b|_)[\s:=#("'\[]*$)(?:\b|_|$)|交易|哈希|签名|簽名|公钥|公鑰|地址|区块|區塊|提交|合约|合約|校验|хеш|хэш|транзакц|подпис|адрес|блок|署名|ハッシュ|取引|トランザクション|해시|거래|트랜잭션|` + publicHexNames + `)` +
		`|(?:\b|_)(?:keys?|wallets?|import|secret|seed|backup|restore)(?:\b|_)|钱包|錢包|密钥|私钥|導入|导入|кошел|ключ|ウォレット|지갑|` + privateHexNames)
	longValue   = regexp.MustCompile(`[0-9A-Za-z]{25}`)
	newSentence = regexp.MustCompile(`(?:[.!?]\s|[。！？])\s*\S*\p{L}|[.!?]\p{Lu}\p{Ll}*\s`)
	inPath      = regexp.MustCompile(`(?:://[^\s?#]*(?:#/[^\s?]*)?/|(?:^|[\s/"'(<])(?:tx|txs|transactions?|blocks?|commits?|blobs?|trees?|objects?|sha256)/|(?:^|[\s"'(<])(?:[\w.-]{1,40}/){2,8})$`)
	privatePath = regexp.MustCompile(`(?i)(?:wallet|key|seed|secret)[\w./-]*$`)
	// A table of files: the name, then the digest.
	afterFile = regexp.MustCompile("(?i)[\\w-]\\.(?:[jt]sx?|go|rs|py|rb|java|c|h|cpp|sql|json|ya?ml|toml|md|txt|csv|pdf|png|jpe?g|svg|css|html?|sh|zip|[tx]?gz|xz|bz2|zst|7z|exe|msi|dmg|pkg|deb|rpm|apk|ipa|appimage|whl|jar|wasm|bin|iso|img)[\"'`)]*[\\s|:=]{0,5}[\"'`]?$")
	// A line of sha256sum: the digest, then the name of the file.
	checksumFile = regexp.MustCompile(`^(?:  | \*)(\S*\w\S*)[ \t\r]*(?:\n|$)`)
	fileEnding   = regexp.MustCompile(`\w\.\w{1,12}$`)
	fileName     = regexp.MustCompile(`\w[./_-]\w|^\./|^[A-Z]\p{L}+$`)
	// Between two in a list: a comma or a new line, maybe with a note behind the
	// one before, such as an amount.
	nextInList = regexp.MustCompile(`^(?:[^\p{L}\n]{1,12}|[ \t]*(?:and|und|y|et|e|и|和)[ \t]+|[^\n]{0,40}\r?\n[^\p{L}\n]{0,12})$`)
)

// hexKeySpans finds raw private keys: 64 hexadecimal digits. A transaction hash
// looks the same, so they stay only if something says that they are public: a
// word next to them or in the line above, or the address of a page. A list has
// one heading for all.
func hexKeySpans(text string) []span {
	var found []span
	about := aboutKeys.MatchString(text)
	public, last := false, 0
	for _, m := range longHex.FindAllStringIndex(text, -1) {
		v := span{m[0], m[1]}
		front := text[max(last, v.start-128):v.start]
		exact := strings.Trim(text[v.start:v.end], "0xX") != "" && (v.end-v.start == 64 && text[v.start+1]|0x20 != 'x' || v.end-v.start == 66 && text[v.start+1]|0x20 == 'x') &&
			!isAlnumAt(text, v.start-1) && !isAlnumAt(text, v.end)
		switch {
		case hashLabel.MatchString(text[max(0, v.start-32):v.start]):
			public = true
		case about && !isInPath(front):
			public = false
		case !exact:
			last = v.end
			continue
		default:
			public = isPublicHex(front, text[v.end:min(len(text), v.end+128)], public && last > 0)
		}
		last = v.end
		if !public {
			found = append(found, v)
		}
	}
	return found
}

func isAlnumAt(text string, i int) bool {
	return i >= 0 && i < len(text) && (isDigit(rune(text[i])) || isLetter(rune(text[i])))
}

// isInPath: a part of a URL, or of a path that isn't about keys.
func isInPath(front string) bool {
	m := inPath.FindString(front)
	return strings.Contains(m, "://") || m != "" && !privatePath.MatchString(m)
}

// isPublicHex judges 64 hexadecimal digits by what stands in front of them, up
// to the previous ones, and behind them. listed says that those were public.
func isPublicHex(front, behind string, listed bool) bool {
	if isInPath(front) {
		return true
	}
	// The line, or the one above if there is no word in front.
	near := front[strings.LastIndexByte(front, '\n')+1:]
	first := strings.IndexFunc(near, isWordRune) < 0
	if first {
		near = strings.TrimRight(front[:len(front)-len(near)], " \t\r\n")
		near = near[strings.LastIndexByte(near, '\n')+1:]
	}
	if first && isFileBehind(behind, isPrivate(near) && !fileEnding.MatchString(near)) {
		return true
	}
	if all := hexMeaning.FindAllStringSubmatchIndex(near, -1); len(all) > 0 {
		m := all[len(all)-1]
		if m[2] < 0 {
			return false
		}
		// "Address: 0xdAC1..." and "The tx failed. Take this one:" are about
		// something else.
		if rest := near[m[1]:]; !longValue.MatchString(rest) && !newSentence.MatchString(rest) {
			return true
		}
	}
	if afterFile.MatchString(near) {
		return true
	}
	behind, _, _ = strings.Cut(behind[:min(len(behind), 24)], "\n")
	if m := hexMeaning.FindStringSubmatchIndex(behind); m != nil {
		return m[2] >= 0
	}
	return listed && nextInList.MatchString(front) && !newSentence.MatchString(front) && !isPrivate(front)
}

// isFileBehind: a line of sha256sum has a name with an ending, in parts, or such
// as README. "H  backup" and a second key are none, nor is "H  Alice" if the line
// above is about wallets.
func isFileBehind(behind string, private bool) bool {
	m := checksumFile.FindStringSubmatch(behind)
	return m != nil && (fileEnding.MatchString(m[1]) || fileName.MatchString(m[1]) && !private && !isPrivate(m[1]) && !longValue.MatchString(m[1]))
}

// isPrivate reports words such as "wallet" and "key".
func isPrivate(s string) bool {
	return slices.ContainsFunc(hexMeaning.FindAllStringSubmatchIndex(s, -1), func(m []int) bool { return m[2] < 0 })
}
