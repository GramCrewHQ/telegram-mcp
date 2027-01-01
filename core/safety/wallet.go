package safety

import (
	"crypto/sha256"
	_ "embed"
	"slices"
	"strings"
)

// This file finds what opens a crypto wallet and proves itself with a checksum:
// seed phrases and private keys in Base58Check. They need no words around them.
// Raw keys have no checksum, see contextSpans.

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

// walletKeySpans finds private keys in Base58Check: WIF, as Bitcoin, Litecoin,
// Dogecoin and others write one, and extended keys (xprv, zprv, tprv).
func walletKeySpans(text string) []span {
	var found []span
	for i := 0; i < len(text); i++ {
		start := i
		for i < len(text) && (isDigit(rune(text[i])) || isLetter(rune(text[i]))) {
			i++
		}
		if n := i - start; n == 51 || n == 52 || n >= 110 && n <= 112 {
			if privateKey(base58Check(text[start:i])) {
				found = append(found, span{start, i})
			}
		}
	}
	return found
}

// privateKey tells private keys from addresses and public keys by their layout.
func privateKey(b []byte) bool {
	switch len(b) {
	case 33: // version, key
		return b[0] >= 0x80
	case 34: // version, key, 1 for a compressed public key
		return b[0] >= 0x80 && b[33] == 1
	case 78: // an extended key; a public one has 2 or 3 here
		return b[45] == 0
	}
	return false
}

const base58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// base58Check decodes s and returns it without its checksum, or nil if that is
// wrong. No private key starts with a zero byte, which is written as 1.
func base58Check(s string) []byte {
	if strings.HasPrefix(s, "1") {
		return nil
	}
	var buf [84]byte // 112 characters hold less
	first := len(buf)
	for i := range len(s) {
		carry := strings.IndexByte(base58, s[i])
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
	b := buf[first:]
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
