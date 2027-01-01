package safety

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math/big"
	"strings"
	"testing"
)

// made returns n bytes that are always the same for the same name.
func made(name string, n int) []byte {
	var b []byte
	for i := 0; len(b) < n; i++ {
		sum := sha256.Sum256(fmt.Append(nil, name, i))
		b = append(b, sum[:]...)
	}
	return b[:n]
}

func toBase58(b []byte) string {
	var s []byte
	for n := new(big.Int).SetBytes(b); n.Sign() > 0; {
		r := new(big.Int)
		n.DivMod(n, big.NewInt(58), r)
		s = append([]byte{base58[r.Int64()]}, s...)
	}
	return string(s)
}

func toArray(b []byte) string { return strings.ReplaceAll(fmt.Sprint(b), " ", ",") }

const addressETH = "0xdAC17F958D2ee523a2206206994597C13D831ec7"

var (
	solana    = ed25519.NewKeyFromSeed(made("solana", 32)) // the seed and the public key
	signature = made("signature", 64)
	rawHex    = hex.EncodeToString(made("raw key", 32))
	otherHex  = hex.EncodeToString(made("another", 32))
	bech32    = strings.Repeat("qpzry9x8gf2tvdw0s3jn54khce6mua7l", 3)
	xrp       = "snY24yGxZHZXRow5" + "cXXw8LesLnLwY"
	xrpEd     = "sEdV9Z41xx3jeFmFu" + "AXgoP51wPQbYwe"
	stellar   = "SDGITXXY4O66Z44SGQABFT6BDHSV" + "BQUYXK7BKPNSDHUECJ4KJGETBYQP"
	bip38     = "6PRU5U67mA33HHE9zHvPGfiwsUyHe" + "gZJfvGHX1sa5AfsqJ5b3X42HXrwYT"
	tezos     = "edsk4DywcmqVYjt54LaSM3yLwcPe" + "MXGGJDh8eHnrK1Dy9XqLGQ9CCs"
	// Like a TON wallet: words of the list with another checksum.
	seedTON = strings.Replace(seed24, "leisure", "lemon", 1)
)

func init() {
	maps.Copy(secretSamples, map[string]struct {
		text string
		gone []string
	}{
		"hex alone":                  {rawHex, []string{rawHex[:16], rawHex[48:]}},
		"hex alone, 0x":              {"0x" + rawHex, []string{rawHex[:16], rawHex[48:]}},
		"hex in capitals":            {strings.ToUpper(rawHex), []string{strings.ToUpper(rawHex[:16])}},
		"hex of a wallet":            {"wallet 0x" + rawHex, []string{rawHex[:16]}},
		"hex and address":            {addressETH + "\n" + rawHex, []string{rawHex[:16]}},
		"hex to import":              {"import this into the app: " + rawHex, []string{rawHex[:16]}},
		"hex key":                    {"here is the key " + rawHex, []string{rawHex[:16]}},
		"hex in key.txt":             {"key.txt: " + rawHex, []string{rawHex[:16]}},
		"hex after a site":           {"example.com " + rawHex, []string{rawHex[:16]}},
		"hex below address":          {"Address: " + addressETH + "\n" + rawHex, []string{rawHex[:16]}},
		"hex after address":          {"地址：" + addressETH + " " + rawHex, []string{rawHex[:16]}},
		"hex with a note":            {"wallet 0x" + rawHex + "  old one", []string{rawHex[:16]}},
		"hex, then a note":           {rawHex + "  my backup", []string{rawHex[:16]}},
		"hex, blocked wallet":        {"My wallet is blocked: " + rawHex, []string{rawHex[:16]}},
		"hex after a hash":           {"tx " + otherHex + "\n\nAnd this is what you need to restore it: " + rawHex, []string{rawHex[:16]}},
		"hex and a hash":             {"tx " + otherHex + " and my backup " + rawHex, []string{rawHex[:16]}},
		"hex, next sentence":         {"The tx failed. Try this one: " + rawHex, []string{rawHex[:16]}},
		"hex of a deployer":          {"contract deployer: " + rawHex, []string{rawHex[:16]}},
		"hex below wallet address":   {"wallet address: " + addressETH + "\n" + rawHex, []string{rawHex[:16]}},
		"hex below address, chinese": {"钱包地址：" + addressETH + "\n" + rawHex, []string{rawHex[:16]}},
		"hex next to an id":          {`{"id": 1, "k": "0x` + rawHex + `"}`, []string{rawHex[:16]}},
		"hex below an id":            {"account id 42\n0x" + rawHex, []string{rawHex[:16]}},
		"hex to deploy":              {"Deploy contract with 0x" + rawHex, []string{rawHex[:16]}},
		"hex after a link":           {"Check https://etherscan.io/tx/0x" + otherHex + "\n\nBackup account:\n0x" + rawHex, []string{rawHex[:16]}},
		"hex after tx, address":      {"tx: 0x" + otherHex + "\n" + addressETH + "\n0x" + rawHex, []string{rawHex[:16]}},
		"hex, wallet/":               {"wallet/0x" + rawHex, []string{rawHex[:16]}},
		"hex, keys/":                 {"backup/keys/" + rawHex, []string{rawHex[:16]}},
		"nostr in capitals":          {"NSEC1" + strings.ToUpper(bech32[:58]), []string{strings.ToUpper(bech32[:20])}},
		"ed25519 in hex, 0x":         {"0x" + hex.EncodeToString(solana), []string{hex.EncodeToString(solana)[:16]}},
		"hex, same line":             {"tx: " + otherHex + ". My backup:\n" + rawHex, []string{rawHex[:16]}},
		"hex, same line 2":           {"tx: " + otherHex + ". My spare one\n" + rawHex, []string{rawHex[:16]}},
		"hex, a backup":              {"tx: " + otherHex + " and a backup\n" + rawHex, []string{rawHex[:16]}},
		"hex, no file":               {rawHex + "  0x" + otherHex[:40], []string{rawHex[:16]}},
		"hex, two in a line":         {rawHex + "  " + otherHex, []string{rawHex[:16], otherHex[:16]}},
		"hex, a small word":          {"Address: 0x" + otherHex[:40] + "\n" + rawHex + "  main", []string{rawHex[:16]}},
		"hex, no space":              {"tx: " + otherHex + ".My other one:\n" + rawHex, []string{rawHex[:16]}},
		"hex, a name":                {"My wallet:\n" + rawHex + "  Alice", []string{rawHex[:16]}},
		"hex, one word":              {rawHex + "  backup", []string{rawHex[:16]}},
		"hex key after tx":           {"The tx failed. Use the other key: " + rawHex, []string{rawHex[:16]}},
		"hex next to a tx":           {"tx " + otherHex + "\nkey " + rawHex, []string{rawHex[:16]}},
		"hex chinese wallet":         {"钱包 " + rawHex, []string{rawHex[:16]}},
		"solana":                     {toBase58(solana), []string{toBase58(solana)[:12], toBase58(solana)[76:]}},
		"solana file":                {toArray(solana), []string{toArray(solana)[1:40]}},
		"near":                       {"ed25519:" + toBase58(solana), []string{toBase58(solana)[:12]}},
		"ed25519 in hex":             {hex.EncodeToString(solana), []string{hex.EncodeToString(solana)[:16]}},
		"sui":                        {"suiprivkey1" + bech32[:59], []string{bech32[:20]}},
		"nostr":                      {"nsec1" + bech32[:58], []string{bech32[:20]}},
		"cardano":                    {"addr_xsk1" + bech32[:90], []string{bech32[:20]}},
		"stellar":                    {stellar, []string{stellar[:12], stellar[44:]}},
		"xrp":                        {xrp, []string{xrp[:10], xrp[20:]}},
		"xrp ed25519":                {xrpEd, []string{xrpEd[:10], xrpEd[20:]}},
		"bip38":                      {bip38, []string{bip38[:12], bip38[44:]}},
		"tezos":                      {tezos, []string{tezos[:12], tezos[44:]}},
		"eos":                        {"PVT_K1_" + wif[:50], []string{wif[:20]}},
		"seed of ton":                {seedTON, []string{"lemon", "miracle else"}},
		"seed of 25 words":           {seed24 + " zoo", []string{"leisure", "zoo"}},
		"keystore":                   {`{"version":3,"id":"x","crypto":{"ciphertext":"` + rawHex + `","cipherparams":{"iv":"83dbcc02d8ccb40e466191a123791e0e"},"cipher":"aes-128-ctr","kdf":"scrypt","mac":"` + otherHex + `"}}`, []string{rawHex[:16], otherHex[:16]}},
		"keystore, short":            {`{"crypto":{"ciphertext":"` + rawHex[:48] + `","kdf":"pbkdf2"}}`, []string{rawHex[:16]}},
		"keystore in a string":       {`"{\"Crypto\":{\"ciphertext\":\"` + rawHex + `\"}}"`, []string{rawHex[:16]}},
	})
}

func TestPublicValuesStay(t *testing.T) {
	list := rawHex + "\n" + otherHex
	for _, s := range []string{
		// 64 hexadecimal digits with words that say what they are.
		"tx " + rawHex, "tx: 0x" + rawHex, "TxID\n" + rawHex, "txHash=" + rawHex, `{"transactionHash":"0x` + rawHex + `","blockHash":"0x` + otherHex + `"}`,
		"here is the transaction you asked for: " + rawHex, rawHex + " is the tx hash", "0x" + rawHex + " (tx)", "commit " + rawHex, "block 0x" + rawHex, "signature: " + rawHex, "public key " + rawHex, "pubkey " + rawHex,
		"merkle root " + rawHex, "object id 0x" + rawHex, "contract 0x" + rawHex, "Sui address: 0x" + rawHex, "topic0 0x" + rawHex, "sha256:" + rawHex, "image@sha256:" + rawHex, "sha256 = \"" + rawHex + "\"", "checksum = \"" + rawHex + "\"",
		"交易哈希：" + rawHex, "交易 " + rawHex, "哈希\n" + rawHex, "区块 " + rawHex, "公钥：" + rawHex, "хеш транзакции " + rawHex, "hash de la transacción: " + rawHex, "トランザクション " + rawHex, "거래 해시: " + rawHex,
		// Addresses of sites.
		"https://tronscan.org/#/transaction/" + rawHex, "https://etherscan.io/tx/0x" + rawHex, "https://mempool.space/block/" + rawHex + "?a=1", "tronscan.org/#/transaction/" + rawHex, "see /tx/0x" + rawHex, "https://example.com/blobs/" + rawHex,
		// Lists need one heading.
		"0x" + strings.Repeat("0", 64), "blobs/" + rawHex,
		rawHex + "  backup.zip", "SHA256SUMS\n" + rawHex + "  backup.zip\n" + otherHex + "  LICENSE", rawHex + "  ./gramcrew", rawHex + "  Dockerfile", rawHex + "  README\n" + otherHex + "  LICENSE", "block #123456: " + rawHex, "block 123,456 " + rawHex, "tx: " + rawHex + " 1.5 USDT\n" + otherHex + " 2.25USDT",
		"Transactions:\n" + list, "SHA256SUMS\n" + list, "SHA256SUMS:\n" + list + "\n" + rawHex, "Commits:\r\n* " + rawHex + "\r\n* " + otherHex, "txs: " + rawHex + " and " + otherHex, "txids:\n- " + rawHex + "\n- " + otherHex, "tx hashes: " + rawHex + ", " + otherHex, "TRX payouts, tx:\n" + rawHex + " 200 USDT\n" + otherHex + " 300 USDT", `"txs": ["` + rawHex + `", "` + otherHex + `"]`,
		// Checksum files and code.
		rawHex + "  gramcrew_linux_amd64.tar.gz\n" + otherHex + "  gramcrew_darwin_arm64.tar.gz", rawHex + " *setup.exe", "```\nsha256sum app.zip\n" + rawHex + "  app.zip\n```", "--hash=sha256:" + rawHex, rawHex + " refs/heads/main\n" + otherHex + " refs/tags/v1", "testdata/fuzz/FuzzFail/" + rawHex, "| `src/app.spec.ts` | `" + rawHex + "` |", `"src/core.ts": "` + rawHex + `"`, "app.zip " + rawHex, `{"id":"` + rawHex + `","pubkey":"` + otherHex + `"}`,

		// As long as a Solana key, but the halves don't belong together.
		toBase58(signature), "https://solscan.io/tx/" + toBase58(signature), toArray(signature), toArray(made("x", 32)), hex.EncodeToString(signature), toBase58(solana[32:]),
		"npub1" + bech32[:58], "sui1" + bech32[:40], "addr1" + bech32[:90], "cosmos1" + bech32[:38], "ltc1" + bech32[:39],
		"G" + stellar[1:], "S" + strings.Repeat("A", 55), "GDGITXXY4O66Z44SGQABFT6BDHSVBQUYXK7BKPNSDHUECJ4KJGETA4DQ", "rPEPPER7kfTD9w2To4CQk6UCfuHM9c6GDY", "s" + xrp[2:] + "a", "sincerelyyoursandbestregards",
		"EQDtFpEwcFAEcRe5mLVh2N6C0x-_hJEM7W61_JLnSF74p4q2", "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", addressETH, "tz1VSUr8wwNhLAzempoch5d6hLRiTh8Cjcjb", `{"ciphertext":"hello"}`,
	} {
		if got := DefaultFilters().Apply(s); got.Secrets != 0 || got.Text != s {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
}

// What 64 digits alone cost: these are public, and nothing in them says so.
func TestHexWithoutALabelIsHidden(t *testing.T) {
	for _, s := range []string{rawHex, "paid, 200 USDT " + rawHex, "已付款 " + rawHex, rawHex + "\n" + otherHex} {
		if got := DefaultFilters().Apply(s); strings.Contains(got.Text, rawHex) || strings.Contains(got.Text, otherHex) {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
}
