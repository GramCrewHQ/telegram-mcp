package safety

import (
	"encoding/base64"
	"encoding/binary"
	"maps"
	"strings"
	"testing"
)

// The strings in which Telegram libraries keep a login.
func telethon(ip string) string {
	b := append([]byte{2}, ip...)
	b = binary.BigEndian.AppendUint16(b, 443)
	return "1" + base64.URLEncoding.EncodeToString(append(b, made("auth key", 256)...))
}

func gramJS() string {
	ip := "149.154.167.50"
	b := binary.BigEndian.AppendUint16([]byte{2}, uint16(len(ip)))
	b = binary.BigEndian.AppendUint16(append(b, ip...), 443)
	return "1" + base64.StdEncoding.EncodeToString(append(b, made("auth key", 256)...))
}

func pyrogram() string {
	b := append([]byte{2, 0, 0, 48, 57, 0}, made("auth key", 256)...) // data center, api_id, test mode
	b = binary.BigEndian.AppendUint64(b, 5234567890)
	return base64.RawURLEncoding.EncodeToString(append(b, 0))
}

func oldPyrogram() string {
	b := append([]byte{2, 0}, made("auth key", 256)...)
	b = binary.BigEndian.AppendUint64(b, 5234567890)
	return base64.RawURLEncoding.EncodeToString(append(b, 0))
}

func init() {
	key := strings.Trim(base64.RawURLEncoding.EncodeToString(made("session", 260)), "-_")
	ends := func(s string) []string { return []string{s[:20], s[len(s)-20:]} }
	totp := "JBSW" + " Y3DP EHPK" + " 3PXP"
	samples := map[string]struct {
		text string
		gone []string
	}{
		"telethon":        {telethon("\x95\x9a\xa7\x32"), ends(telethon("\x95\x9a\xa7\x32"))},
		"telethon ipv6":   {telethon(string(made("ip", 16))), ends(telethon(string(made("ip", 16))))},
		"gramjs":          {gramJS(), ends(gramJS())},
		"pyrogram":        {pyrogram(), ends(pyrogram())},
		"pyrogram 1":      {oldPyrogram(), ends(oldPyrogram())},
		"session labeled": {"my string session: " + key, ends(key)},
		"session env":     {"STRING_SESSION=" + key, ends(key)},
		"session chinese": {"会话串 " + key, ends(key)},

		"totp in eights":      {"setup key: JBSWY3DP EHPK3PXP", []string{"JBSWY3DP", "EHPK3PXP"}},
		"totp of letters":     {"setup key: JBSW YDPE HPKA PXPB", []string{"JBSW", "YDPE", "PXPB"}},
		"totp, small":         {"secret key: jbswy3dpehpk3pxp", []string{"jbswy3dp"}},
		"login with @":        {"bob@example.com:P@ssw0rd1", []string{"P@ssw0rd1", "ssw0rd"}},
		"login with digits":   {"bob@example.com:48219377", []string{"48219377"}},
		"link ends with -":    {"https://example.com/magic/q8Zr4LmX2vTn7KpWq8Zr-", []string{"q8Zr", "q8Zr-"}},
		"link ends with _":    {"https://example.com/login/q8Zr4LmX2vTn7KpWq8_?a=1", []string{"q8Zr", "q8_"}},
		"link of letters":     {"https://example.com/magic/qXzRtLmXkvTnHKpWqBZrSd", []string{"qXzRtLmX"}},
		"totp for":            {"My 2FA setup key for GitHub is JBSW Y3DP EHPK 3PXP", []string{"JBSW", "3PXP"}},
		"totp (x)":            {"TOTP secret (Binance): JBSW Y3DP EHPK 3PXP", []string{"JBSW", "3PXP"}},
		"totp chinese (x)":    {"两步验证密钥（GitHub）：JBSW Y3DP EHPK 3PXP", []string{"JBSW", "3PXP"}},
		"login with @ and /":  {"bob@example.com:P@ss/word1", []string{"P@ss", "word1"}},
		"login, @ and name":   {"账号：bob@example.com / Admin@123", []string{"Admin@123"}},
		"link, escaped":       {"https://example.com/reset-password?t=ab12cd34ef56%2Bgh78ij90%3D%3D", []string{"ab12cd34", "gh78ij90"}},
		"totp, small letters": {"TOTP setup key: qzbn ewaj pvgk lsxd", []string{"qzbn", "lsxd"}},
		"totp, then text":     {"setup key: jbsw y3dp ehpk 3pxp please enter it", []string{"jbsw", "3pxp"}},
		"totp of 26":          {"setup key: JBSW Y3DP EHPK 3PXP JBSW Y3DP EH", []string{"JBSW", " EH"}},
		"link of letters 2":   {"https://example.com/magic/QxvdLtgjbFdnpxkWZuaedbcs", []string{"QxvdLtgj"}},
		"login with a comma":  {"bob@example.com:Summer,2026", []string{"Summer", "2026"}},
		"login, semicolon":    {"bob@example.com:Summer;2026", []string{"Summer", "2026"}},
		"pin first":           {"482193 is your login PIN", []string{"482193"}},
		"passcode first":      {"482193 is your security passcode", []string{"482193"}},
		"totp, two groups":    {"TOTP setup key: qzbnewaj pvgklsxd", []string{"qzbnewaj", "pvgklsxd"}},
		"totp of 16":          {"TOTP setup key: QZBN2 WAJPV GKLSX D", []string{"QZBN2", " D"}},
		"login in a list":     {"bob@example.com:x,amy@example.com:Tulip4821", []string{"Tulip4821"}},
		"login in a list 2":   {"bob@example.com:x;amy@example.com:Tulip4821", []string{"Tulip4821"}},
		"totp:":               {"TOTP: JBSWY3DPEHPK3PXP", []string{"JBSWY3DP"}},
		"totp":                {"setup key: " + totp, []string{"JBSW", "Y3DP", "3PXP"}},
		"totp glued":          {"2FA secret key: " + strings.ReplaceAll(totp, " ", ""), []string{"JBSW", "3PXP"}},
		"totp google":         {"Authenticator setup key is " + strings.ToLower(totp), []string{"jbsw", "3pxp"}},
		"totp dashes":         {"manual entry key " + strings.ReplaceAll(totp, " ", "-"), []string{"JBSW", "3PXP"}},
		"totp chinese":        {"两步验证密钥：" + totp, []string{"JBSW", "3PXP"}},
		"totp russian":        {"ключ настройки: " + totp, []string{"JBSW", "3PXP"}},
		"totp url":            {"otpauth://totp/Example:bob?secret=" + strings.ReplaceAll(totp, " ", "") + "&issuer=Example", []string{"JBSW", "3PXP"}},

		"login pair":         {"login: bob@example.com / Tulip4821", []string{"Tulip4821"}},
		"login pair, glued":  {"bob@example.com:Tulip4821", []string{"Tulip4821"}},
		"login pair, pipe":   {"bob@example.com | Tulip#48", []string{"Tulip#48"}},
		"login pair, name":   {"user: bob / Tulip4821", []string{"Tulip4821"}},
		"login pair, slash":  {"account: bob/Tulip4821", []string{"Tulip4821"}},
		"login pair chinese": {"账号：bob@example.com / Tulip4821", []string{"Tulip4821"}},
		"login pair russian": {"логин: bob : Tulip4821", []string{"Tulip4821"}},

		"wifi code":            {"WIFI:T:WPA;S:Office;P:sunflower;;", []string{"sunflower"}},
		"wifi, password first": {`WIFI:P:sun\;flower;T:WPA;S:Office;;`, []string{"sun", "flower"}},

		"magic link":     {"https://app.example.com/magic/" + alnum40, []string{alnum20}},
		"login link":     {"https://example.com/auth/login/" + alnum20 + "?next=1", []string{alnum20}},
		"reset link":     {"https://example.com/reset-password/" + alnum20, []string{alnum20}},
		"invite link":    {"https://example.com/invite/550e8400-e29b-41d4-a716-446655440000", []string{"550e8400", "446655440000"}},
		"magic in query": {"https://example.com/magic-link?t=" + alnum40, []string{alnum20}},

		"azure storage": {"DefaultEndpointsProtocol=https;AccountName=x;AccountKey=" + alnum40 + alnum40 + "abcdef==;EndpointSuffix=core.windows.net", []string{alnum20, "abcdef=="}},
		"azure bus":     {"Endpoint=sb://x.servicebus.windows.net/;SharedAccessKeyName=Root;SharedAccessKey=" + alnum40 + "abc=", []string{alnum20, "abc="}},
		"figma":         {"figd" + "_" + alnum40, []string{alnum20}},
		"airtable":      {"pat" + alnum20[:14] + "." + hex64, []string{hex32}},
		"putty":         {"PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none\nComment: x\nPublic-Lines: 1\nAAAAC3NzaC1lZDI1NTE5\nPrivate-Lines: 2\nAAAAIHsecretsecret1\nsecretsecret2==\nPrivate-MAC: " + hex64, []string{"IHsecret", "secret2", hex32}},
	}
	for name, token := range map[string]string{
		"doppler": "dp.pt." + alnum40, "easypost": "EZAK" + alnum40 + alnum20[:14], "flutterwave": "FLWSECK" + "-" + hex32 + "-X", "hubspot": "pat-na1-" + "550e8400-e29b-41d4-a716-446655440000", "mailchimp": hex32 + "-us12",
		"netlify": "nfp_" + alnum40, "planetscale": "pscale_tkn_" + alnum40, "pulumi": "pul-" + hex32 + "01234567", "rubygems": "rubygems_" + hex32 + hex32[:16], "brevo": "xkeysib-" + hex64 + "-" + alnum20[:16], "shippo": "shippo_live_" + hex32 + "01234567",
		"typeform": "tfp_" + alnum40 + alnum20, "langsmith": "lsv2_pt_" + hex32 + "_0123456789", "openshift": "sha256~" + alnum40 + "abc", "plaid": "access-production-550e8400-e29b-41d4-a716-446655440000", "nvidia": "nvapi-" + alnum40 + alnum20, "elevenlabs": "sk_" + hex32 + hex32[:16],
		"heroku": "HRKU-AA" + alnum40 + alnum20[:18], "1password": "ops_eyJ" + alnum40 + alnum40, "square": "EAAA" + alnum40 + alnum20, "tavily": "tvly-" + alnum20 + alnum20, "firecrawl": "fc-" + hex32, "jfrog": "AKCp" + alnum40 + alnum20 + alnum20[:9], "adafruit": "aio_" + alnum20 + alnum20[:8],
	} {
		samples[name] = struct {
			text string
			gone []string
		}{token, []string{token[len(token)-8:]}}
	}
	maps.Copy(secretSamples, samples)
}

func TestLoginsKeepTheRest(t *testing.T) {
	for in, want := range map[string]string{
		"login: bob@example.com / Tulip4821":            "login: bob@example.com / [redacted secret]",
		"bob@example.com:Tulip4821\nann@example.com:x":  "bob@example.com:[redacted secret]\nann@example.com:x",
		"WIFI:T:WPA;S:Office;P:sunflower;;":             "WIFI:T:WPA;S:Office;P:[redacted secret];;",
		"https://example.com/reset/" + alnum20 + "?a=1": "https://example.com/reset/[redacted secret]?a=1",
	} {
		if got := DefaultFilters().Apply(in); got.Text != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got.Text, want)
		}
	}
	for _, s := range []string{
		"bob@example.com: see you", "bob@example.com: meeting notes for 2026", "Email: bob@example.com / Phone: +1 415 555 2671", "contact: bob@example.com, room 204", "git@github.com:org/repo2.git", "scp x bob@example.com:/home/bob2/file", "bob@example.com:8080", "bob@example.com:backup2026.tar", "login: https://example.com/a1b2c3", "login: see below", "user: bob / admin", "account: ACME Corp / 2026-12-31", "Account: ACME / 1,204.50 USD",
		"WIFI:T:nopass;S:Cafe;;", "the WIFI: P is strong", "setup key: see the manual", "the setup key will help with your new tool", "Authenticator app", "security key: this will only work once more", "key: value",
		"https://example.com/login", "https://example.com/login?next=/dashboard", "https://example.com/blog/how-to-reset-your-password-in-2026", "https://example.com/invite/team-alpha", "https://example.com/products/" + alnum20, "https://github.com/org/repo/commit/0123456789abcdef0123456789abcdef01234567", "https://docs.example.com/reset-password-guide-for-admins-2026", "https://t.me/gramcrew/123", "https://example.com/magic-the-gathering-cards-2026-set-list",
		"2FA will keep your data safe", "2FA code will only work once", "2FA: keep your data safe", "bob@example.com:Alice，1200元", "bob@example.com:Alice,1200.00 USD", "bob@example.com:Alice,1200 EUR",
		"session string is missing", "data:image/png;base64," + strings.Repeat("iVBORw0KGgoAAAANSUhEUgAA", 15), strings.Repeat("abcdefgh12345678", 22), "fc-barcelona", "pat-a-cake", "sha256~abc", "nfp_season",
	} {
		if got := DefaultFilters().Apply(s); got.Secrets != 0 || got.Text != s {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
}
