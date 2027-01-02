package safety

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// In JSON without spaces, everything up to the end is one word. # stands for
// what has to be hidden; the rest has to stay.
func TestOnlyTheValueIsHiddenInJSON(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		// A field for a user is no login with a password.
		{`{"event":"login","user":"u0","ok":true,"city":"Lima"}`, `{"event":"login","user":"u0","ok":true,"city":"Lima"}`},
		{`{"id":1,"login":"ann","user":"u0","city":"Lima"}`, `{"id":1,"login":"ann","user":"u0","city":"Lima"}`},
		{`{"userId":"u12345","ok":true,"city":"Lima"}`, `{"userId":"u12345","ok":true,"city":"Lima"}`},
		{`{"user_id":123456789,"username":"ann_2024","email":"ann@example.com","ok":true}`, `{"user_id":123456789,"username":"ann_2024","email":"ann@example.com","ok":true}`},
		{`{"user":{"id":"u12345","name":"Bob"},"at":"2026-01-02T10:20:30Z"}`, `{"user":{"id":"u12345","name":"Bob"},"at":"2026-01-02T10:20:30Z"}`},
		{`{"account":12345,"user":null,"login":false,"build":"a1b2c3"}`, `{"account":12345,"user":null,"login":false,"build":"a1b2c3"}`},
		{`{'user':'u0','ok':True,'city':'Lima1'}`, `{'user':'u0','ok':True,'city':'Lima1'}`},
		{`"{\"user\":\"u0\",\"ok\":true,\"city\":\"Lima\"}"`, `"{\"user\":\"u0\",\"ok\":true,\"city\":\"Lima\"}"`},
		{`{"userAgent":"curl/8.4.0a","user_time":"2026-01-02T10:20:30Z"}`, `{"userAgent":"curl/8.4.0a","user_time":"2026-01-02T10:20:30Z"}`},

		// true, false, null and numbers end with the field.
		{`{"use_secret_chats":false,"system_language_code":"en"}`, `{"use_secret_chats":false,"system_language_code":"en"}`},
		{`{"password":null,"city":"Lima"},{"secret":true,"x":1}`, `{"password":null,"city":"Lima"},{"secret":true,"x":1}`},
		{`{"a":{"secret":false},"city":"Lima"}`, `{"a":{"secret":false},"city":"Lima"}`},
		{`{secret:false,lang:"en",x:1}`, `{secret:false,lang:"en",x:1}`},
		{`{"secrets":{},"city":"Lima"}`, `{"secrets":{},"city":"Lima"}`},
		{`{"password":12345678,"user":"bob","city":"Lima"}`, `{"password":#,"user":"bob","city":"Lima"}`},
		{`{"password":{"value":"Tulip4821"},"city":"Lima"}`, `{"password":#,"city":"Lima"}`},

		// Real secrets still go, and nothing else.
		{`{"user":"bob","password":"Tulip4821","city":"Lima"}`, `{"user":"bob","password":"#","city":"Lima"}`},
		{`{"password":"Tulip4821","user":"bob","city":"Lima"}`, `{"password":"#","user":"bob","city":"Lima"}`},
		{`{"user":"bob","p":"Tulip4821","city":"Lima"}`, `{"user":"bob","p":"#","city":"Lima"}`},
		{`{"login":"bob","ok":true,"auth":"Tulip4821"}`, `{"login":"bob","ok":true,"auth":"#"}`},
		{`{"login":"bob:Tulip4821","city":"Lima"}`, `{"login":"bob:#","city":"Lima"}`},
		{`{"account":"bob / Tulip4821","city":"Lima"}`, `{"account":"bob / #","city":"Lima"}`},
		{`{"accounts":{"bob":"Tulip4821","ann":"Rose9931"},"city":"Lima"}`, `{"accounts":{"bob":"#","ann":"#"},"city":"Lima"}`},
		{`{"user1":"Tulip4821","user2":"Rose9931","city":"Lima"}`, `{"user1":"#","user2":"#","city":"Lima"}`},
		{`{\"user\":\"bob\",\"password\":\"Tulip4821\",\"city\":\"Lima\"}`, `{\"user\":\"bob\",\"password\":\"#\",\"city\":\"Lima\"}`},
		{`{"note":"login: bob / Tulip4821","ok":true,"city":"Lima"}`, `{"note":"login: bob / #","ok":true,"city":"Lima"}`},
		{`{"a":"bob@example.com:Tulip4821","b":"ann@example.com:Rose9931","city":"Lima"}`, `{"a":"bob@example.com:#","b":"ann@example.com:#","city":"Lima"}`},
		{`["bob@example.com:Tulip4821"],[1]`, `["bob@example.com:#"],[1]`},
		{`{"session_token":"95e62a0f72da655e02ac91f5","user":"u0","ok":true}`, `{"session_token":"#","user":"u0","ok":true}`},
		{`{"api_key":"q8Zr4LmX2vTn7KpW","login":"ann","user":"u0"}`, `{"api_key":"#","login":"ann","user":"u0"}`},
		{`{"authorization":"Bearer abcdef123456","user":"bob","city":"Lima"}`, `{"authorization":"Bearer #","user":"bob","city":"Lima"}`},
		{`{"cookie":"a=b","user":"bob","city":"Lima"}`, `{"cookie":"#","user":"bob","city":"Lima"}`},
		{`{"url":"https://a.example/?token=ab12cd34ef","user":"bob","city":"Lima"}`, `{"url":"https://a.example/?token=#","user":"bob","city":"Lima"}`},

		// The name of a login can have another part, and a list of them is no record.
		{`{"login":"u:123456","city":"Lima"}`, `{"login":"u:#","city":"Lima"}`},
		{`{"login_backup":"bob:Tulip4821","city":"Lima"}`, `{"login_backup":"bob:#","city":"Lima"}`},
		{`{"accounts":{"david":"Tulip4821","ann":"Rose9931"}}`, `{"accounts":{"david":"#","ann":"#"}}`},
		{`{"accounts":{"id":1,"bob":"Tulip4821","ann":993128},"city":"Lima"}`, `{"accounts":{"id":1,"bob":"#","ann":#},"city":"Lima"}`},
		{`{"account":{"type":"string","description":"An ID, an alias or @username. Required."}}`, `{"account":{"type":"string","description":"An ID, an alias or @username. Required."}}`},
		// A password can be anywhere behind the user.
		{`{"user":"u","m":{},"p":"Tulip4821"}`, `{"user":"u","m":{},"p":"#"}`},
		{`{"user":"u","auth":"Tulip4821","p":"Rose9931"}`, `{"user":"u","auth":"#","p":"#"}`},
		{`{"user":"u","p":99312847,"city":"Lima"}`, `{"user":"u","p":#,"city":"Lima"}`},
		{`{"m":{"user":"u"},"list":[1,"a"],"p":"correcthorse"}`, `{"m":{"user":"u"},"list":[1,"a"],"p":"#"}`},
		{`{"user":"u","city":"Lima","p":"Tulip48`, `{"user":"u","city":"Lima","p":"#`},
		{`{"user":"u","auth":"oauth","p":null,"page":2}`, `{"user":"u","auth":"oauth","p":null,"page":2}`},
		// The name is enough for a value that ends with its string.
		{`{"authorization":"qZTr_PaBcDkGvQfW","x":1}`, `{"authorization":"#","x":1}`},
		{`{"url":"?token=qZTr_PaBcDkGvQfW","x":1}`, `{"url":"?token=#","x":1}`},
		{`{"user":"ann","text":"token=qZTr_PaBcDkGvQfW","x":1}`, `{"user":"ann","text":"token=#","x":1}`},
		{`{"user":"ann","pin":"Rose9931","otp":"48213377","key":"qZTr_PaBcDkGvQfW","cookie":"Tulip4821"}`, `{"user":"ann","pin":"#","otp":"#","key":"#","cookie":"#"}`},
		{`{"userId":"bob:Tulip4821","text":"login: ann / 48213377","x":1}`, `{"userId":"bob:#","text":"login: ann / #","x":1}`},
		{`{"users":{"bob":"qZTr_PaBcDkGvQfW"},"x":1}`, `{"users":{"bob":"#"},"x":1}`},
		{`INFO login {"at":1,"p":"Tulip4821","city":"Lima"}`, `INFO login {"at":1,"p":"#","city":"Lima"}`},
		{`account {"bob":"Tulip4821","city":"Lima"}`, `account {"bob":"#","city":"Lima"}`},
		{`INFO login {"users":{"bob":"Tulip4821"},"x":1}`, `INFO login {"users":{"bob":"#"},"x":1}`},
		{`{"user":{"id":1,"p":"Tulip4821"}}`, `{"user":{"id":1,"p":"#"}}`},
		{`{"accounts":{"admin":"Tulip4821","user":"Rose9931","bob":99312847}}`, `{"accounts":{"admin":"#","user":"#","bob":#}}`},
		{`{"user_1":"Tulip4821","login_1":"bob:Rose9931"}`, `{"user_1":"#","login_1":"bob:#"}`},
		{`{"account_prod":"bob:Tulip4821"}`, `{"account_prod":"bob:#"}`},
		{`{"user_name":"bob","p":"123","auth":"Tulip4821"}`, `{"user_name":"bob","p":"123","auth":"#"}`},
		{`{"login":"bob:Tulip4821 extra"}`, `{"login":"bob:# extra"}`},
		{`{"abaNumber":"021000021"}`, `{"abaNumber":"#"}`},
		{`{"w":"WIFI:S:Net\\\\;P:Tulip4821;;"}`, `{"w":"WIFI:S:Net\\\\;P:#;;"}`},
		{`{"password":{"note":"for prod","raw":"Tulip4821"}}`, `{"password":#}`},
		{`{"user":"a", "data":"{\"user\":\"b\",\"pswd\":\"Tulip4821\"}"}`, `{"user":"a", "data":"{\"user\":\"b\",\"pswd\":\"#\"}"}`},
		{`{"user":"u","pswd":{"value":"Tulip4821"},"city":"Lima"}`, `{"user":"u","pswd":{"value":"#"},"city":"Lima"}`},
		{`{"login":"bob;Tulip4821"}`, `{"login":"bob;#"}`},
		{`{"accounts":{"bob":"123456!"}}`, `{"accounts":{"bob":"#"}}`},
		{`{"t":"user u:Abc1!"}`, `{"t":"user u:#"}`},
		{`{"authorization":"Bearer 1password"}`, `{"authorization":"Bearer #"}`},
		{`{"url":"?password=Password!","x":1}`, `{"url":"?password=#","x":1}`},
		{`{"url":"https://h/auth?token=123456789abcdef123456789abcdef12","x":1}`, `{"url":"https://h/auth?token=#","x":1}`},
		{`{"token":12345678,"v":1}`, `{"token":#,"v":1}`},
		{`{"password":{"value": 12345678}}`, `{"password":#}`},
		{`{"user":"u", "zipCode":90210,"couponCode":"AB1234","public_key":"q8Zr4LmX2vTn","compass":"n123456"}`, `{"user":"u", "zipCode":90210,"couponCode":"AB1234","public_key":"q8Zr4LmX2vTn","compass":"n123456"}`},
		{`{"url":"https://h/swap?token=USDT"}`, `{"url":"https://h/swap?token=USDT"}`},
		{`{"authorization":"granted"}`, `{"authorization":"granted"}`},
		{`{"password":{"padding":"` + strings.Repeat("a", 1011) + `é","value":"Tulip4821"}}`, `{"password":#}`},
		{`{"user":"u","a":[` + strings.Repeat("0,", 2034) + `0],"login":"v","pswd":"Tulip4821"}`, `{"user":"u","a":[` + strings.Repeat("0,", 2034) + `0],"login":"v","pswd":"#"}`},
		{`clé for ` + strings.Repeat("a", 1000) + `: ABCD2345EFGH2345`, `clé for ` + strings.Repeat("a", 1000) + `: #`},
		{`ABA` + strings.Repeat(" ", 1013) + `Number: 123456789`, `ABA` + strings.Repeat(" ", 1013) + `Number: #`},
		{`{"user":"bob","user_pw":"Tulip4821","pw1":"Rose9931","auth1":"Oak77213","cred_1":"Elm88214"}`, `{"user":"bob","user_pw":"#","pw1":"#","auth1":"#","cred_1":"#"}`},
		{`{"user":"bob","p":"a1!"}`, `{"user":"bob","p":"#"}`},
		{`{"user":"bob","bio":"` + strings.Repeat("x", 1100) + `","user2":"ann","p":"Tulip4821"}`, `{"user":"bob","bio":"` + strings.Repeat("x", 1100) + `","user2":"ann","p":"#"}`},
		{`[` + strings.Repeat(`{"user":"u000","city":"Lima"},`, 136) + `{"user":"u136","city":"Lima","p":"Tulip4821"}]`, `[` + strings.Repeat(`{"user":"u000","city":"Lima"},`, 136) + `{"user":"u136","city":"Lima","p":"#"}]`},
		{`{"password":{"pad":"` + strings.Repeat("a", 5000) + `","real":"Tulip4821"}}`, `{"password":#`},
		// Text behind an object, and ordinary fields.
		{`{"user":"bob","p":null} please check the invoice for March`, `{"user":"bob","p":null} please check the invoice for March`},
		{`{"user":"bob","p":"Tulip4821"} hello world from Lima`, `{"user":"bob","p":"#"} hello world from Lima`},
		{`[{"user":"bob","p":null},["2026-01-02","Lima"]]`, `[{"user":"bob","p":null},["2026-01-02","Lima"]]`},
		{`{"user": "bob", "postal_code": 10001, "status_code": 2000, "sort_key": "2026-01-02", "next_page_token": "page_2"}`, `{"user": "bob", "postal_code": 10001, "status_code": 2000, "sort_key": "2026-01-02", "next_page_token": "page_2"}`},
		{"a=\"hi\"\ntoken=hello", "a=\"hi\"\ntoken=hello"},
		{`{"a":"hello"} token=word`, `{"a":"hello"} token=word`},
		{"f(\"x\")\nlogin: bob / 1234", "f(\"x\")\nlogin: bob / 1234"},
		{`INFO login {"count":"2026-01-02T10:20:30Z","p":"Tulip4821"}`, `INFO login {"count":"2026-01-02T10:20:30Z","p":"#"}`},
		{`(PASSWORD=true,a:b)`, `(PASSWORD=#`},
		{`{"login":"bob:=$ROSE9931"}`, `{"login":"bob:#"}`},
		{`{"login": "bob:=aB7m!G63"}`, `{"login": "bob:#"}`},
		{`{"user":"bob","userPw":"Tulip4821","loginCreds":"Rose9931","authPass1":"Oak77213"}`, `{"user":"bob","userPw":"#","loginCreds":"#","authPass1":"#"}`},
		{`{"user":"bob","p":"{\"x\":\"Tulip4821\"}"}`, `{"user":"bob","p":"{\"x\":\"#\"}"}`},
		{`{"password":{"value":"` + strings.Repeat("a", 400) + "}" + strings.Repeat("b", 622) + `Tulip4821"}}`, `{"password":#`},
		// Only the quote that opened a string closes it.
		{`{"url":"?password=Tulip4821','Rose9931"}`, `{"url":"?password=#"}`},
		{`{"a":"bob@example.com:Tulip4821','Rose9931","x":1}`, `{"a":"bob@example.com:#","x":1}`},
		{`{"a":"bob@example.com:Tu\",\"lip4821","x":1}`, `{"a":"bob@example.com:#","x":1}`},
		// An address has no code.
		{`{"url":"?password=false,'Tulip4821"}`, `{"url":"?password=#"}`},
		{`{"url":"?password=passwordHash"}`, `{"url":"?password=#"}`},
		{`{"password":"{}"}`, `{"password":"#"}`},
		{`{"password":{"value": "Tulip4821"}}`, `{"password":#}`},
		{`password: false,"Tulip4821"`, `password: #`},
		{`{"ſpw":"Tulip4821"}`, `{"ſpw":"#"}`},
		{`{"totpCle":"ABCD2345EFGH2345"}`, `{"totpCle":"#"}`},
		{`{"abaNumber":123456789}`, `{"abaNumber":#}`},
		{`ABA123-456-789`, `ABA#`},
		{`WIFI:S:x\\;P:Tulip4821;;`, `WIFI:S:x\\;P:#;;`},

		// Outside of JSON, nothing changes.
		{`user: bob / Tulip4821`, `user: bob / #`},
		{`login "bob": Tulip4821`, `login "bob": #`},
		{`login "bob":"Tulip4821"`, `login "bob":#`},
		{`user1:Tulip4821`, `user1:#`},
		{`bob@example.com:Tu",lip4821`, `bob@example.com:#`},
		{`PASSWORD=true,a:b`, `PASSWORD=#`},
		{`password=false,"secret123"`, `password=#`},
		{`password: false,Tulip4821`, `password: #`},
		{`PASSWORD=12345678,x`, `PASSWORD=#`},
	} {
		if got := strings.ReplaceAll(DefaultFilters().Apply(c.in).Text, SecretPlaceholder, "#"); got != c.want {
			t.Errorf("%s\n became %s\n    want %s", c.in, got, c.want)
		}
	}
}

// A column with a credential of its own is no password of the address in front.
func TestNamesOfVariablesStay(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"ann@example.com|prod|WALLET_API_KEY=q8Zr4LmX2vTn7KpW", "ann@example.com|prod|WALLET_API_KEY=#"},
		{"ann@example.com | WALLET_API_KEY=q8Zr4LmX2vTn7KpW", "ann@example.com | WALLET_API_KEY=#"},
		{"ann@example.com;prod;api_token=q8Zr4LmX2vTn7KpW", "ann@example.com;prod;api_token=#"},
		{"user bob | WALLET_API_KEY=q8Zr4LmX2vTn7KpW", "user bob | WALLET_API_KEY=#"},
		{"ann@example.com:Tulip4821|WALLET_API_KEY=q8Zr4LmX2vTn7KpW", "ann@example.com:#|WALLET_API_KEY=#"},
		{"ann@example.com|prod|Tulip4821", "ann@example.com|#"},
		{"ann@example.com:Tul|ip_4=821", "ann@example.com:#"},
		// Nothing else would hide these.
		{"user u:123456|API_KEY=Tulip4821", "user u:#|API_KEY=#"},
		{"ann@example.com:A_B=123456", "ann@example.com:#"},
		{"ann@example.com:FOO_BAR=abcdef", "ann@example.com:#"},
		{"ann@example.com:token=12345678", "ann@example.com:#"},
		{"ann@example.com:abc|A_B=123", "ann@example.com:#"},
		{"ann@example.com:abc|API_KEY=q8Zr4LmX2vTn7KpW", "ann@example.com:#|API_KEY=#"},
		{"user u:prod|DB_PSWD=Tulip4821", "user u:#"},
		{"user u:prod1|PUBLIC_KEY=Tulip4821", "user u:#"},
	} {
		if got := strings.ReplaceAll(DefaultFilters().Apply(c.in).Text, SecretPlaceholder, "#"); got != c.want {
			t.Errorf("%s\n became %s\n    want %s", c.in, got, c.want)
		}
	}
}

// Code that hands on a variable shows no password.
func TestVariablesInCodeStay(t *testing.T) {
	for _, s := range []string{
		"password: passwordHash", "  password: passwordHash,\n", "password: hashedPassword", "password: password_hash", "password = passwordHash",
		"User(password=password_hash, name=n)", "const user = {\n  name: userName,\n  password: userPassword,\n}", "secret: clientSecret,", "password = userPassword;",
	} {
		if got := DefaultFilters().Apply(s); got.Text != s {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
	// Somebody may have chosen these.
	for _, s := range []string{
		"Password: correcthorse", "password: myPassword", "Password: passwordHash", "password: userPassword", "PASSWORD=passwordHash", "password: Tulip4821,", "password: passwordHash1",
		"my password is passwordHash1", "password: summerRose,", "password: my_password",
	} {
		if got := DefaultFilters().Apply(s); got.Secrets != 1 {
			t.Errorf("%q became %q", s, got.Text)
		}
	}
}

// Every secret of the other tests, as a value of JSON without spaces. The fields
// around it must neither keep it from being found nor go with it.
func TestEverySecretInJSON(t *testing.T) {
	encode := func(s string) string {
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false) // <password> stays
		if err := e.Encode(s); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(b.String(), "\n")
	}
	kept := 0
	for name, c := range secretSamples {
		one := encode(c.text)
		twice := encode(`{"user":"ann","text":` + one + `,"city":"Lima"}`)
		for _, in := range []string{
			`{"event":"login","user":"ann","ok":true,"text":` + one + `,"city":"Lima"}`,
			`{"text":` + one + `,"user":"ann","ok":false,"city":"Lima"}`,
			`[{"login":"ann"},{"account":{"id":1,"text":` + one + `},"city":"Lima"}]`,
			`{"payload":` + twice + `,"city":"Lima"}`,
		} {
			got := DefaultFilters().Apply(in).Text
			for _, part := range c.gone {
				switch {
				case strings.Contains(c.text, "\n"): // what needs lines of its own isn't JSON
				case name == "escaped json" && strings.Contains(in, "payload"): // three escapes more
				case strings.Contains(got, strings.Trim(encode(part), `"`)):
					t.Errorf("%s: %q is in\n%s\nfrom %s", name, part, got, in)
				}
			}
			if strings.Contains(got, `"city`) {
				kept++
			}
		}
	}
	if all := 4 * len(secretSamples); kept < all*8/10 {
		t.Errorf("the next field stays in %d of %d texts", kept, all)
	} else {
		t.Logf("the next field stays in %d of %d texts", kept, all)
	}
}

// Files are cut at some length, so JSON can end anywhere.
func TestJSONCutAnywhere(t *testing.T) {
	const in = `{"user":"u","m":{"p":"Tulip4821"},"accounts":{"bob":"Tulip4821"},"user":{"bob":"Tulip4821"},"login":"bob:Tulip4821","token":"Tulip4821","authorization":"Tulip4821","url":"?password=Tulip4821","password":{"value": "Tulip4821"},"x":1}`
	twice, _ := json.Marshal(in)
	for n := range 8 {
		for _, front := range []string{`{"login":"bob:`, `{"user":"u","p":"`, `{"password":{"value":"`} {
			for _, size := range []int{1000, 4070} {
				if got := DefaultFilters().Apply(front + strings.Repeat("a", size+n*3) + strings.Repeat("é", 20) + "Tulip4821").Text; !utf8.ValidString(got) {
					t.Errorf("%.40s with %d letters: no UTF-8", front, size+n*3)
				}
			}
		}
	}
	for _, text := range []string{in, string(twice)} {
		for from := range text {
			DefaultFilters().Apply(text[from:])
		}
		for to := range text {
			if got := DefaultFilters().Apply(text[:to]).Text; strings.Contains(got, "Tulip4821") {
				t.Errorf("%s", got)
			}
		}
	}
}

// A credential behind a user is hidden wherever it stands and whatever is around
// it, and the plain fields stay.
func TestCredentialsBesideUsers(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	pick := func(s ...string) string { return s[r.Intn(len(s))] }
	kept := 0
	const all = 2000
	for range all {
		secret := pick("Tulip4821", "q8Zr4LmX2vTn7KpW", "qZTr_PaBcDkGvQfW", "correct-horse9", "S3cr!t,99", "48213377")
		name := pick("user", "login", "account", "username", "userId", "user_name", "acct", "email", "compte", "user1")
		field := pick(
			`"`+pick("p", "pw", "psw", "pswd", "password", "pass", "pwd", "auth", "creds", "secret", "token", "api_key", "key", "pin", "otp", "cookie", "private_key", "authorization", "sessionToken")+`":"`+secret+`"`,
			`"`+name+`":"bob`+pick(":", "/", " / ", "|")+secret+`"`,
			`"`+pick("accounts", "users", "logins", "account")+`":{"bob":"`+secret+`"}`,
			`"url":"https://a.example/x?`+pick("token", "password", "api_key")+`=`+secret+`"`,
			`"text":"`+pick("password: ", "bob@example.com:", "login: bob / ", "PASSWORD=", "token=")+secret+`"`,
		)
		fields := []string{field, `"city":"Lima"`, `"ok":` + pick("true", "null", "1", "{}", `[1,"a"]`, `{"x":"y"}`), `"at":"2026-01-02T10:20:30Z"`}
		r.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
		in := `{"` + name + `":` + pick(`"ann"`, "17", "null", `{"id":"u1"}`) + `,` + strings.Join(fields, ",") + `}`
		switch r.Intn(4) {
		case 0:
			twice, _ := json.Marshal(in)
			in = `{"payload":` + string(twice) + `,"n":1}`
		case 1:
			in = `[` + in + `,{"id":2}]`
		case 2:
			in = "INFO login " + in
		}
		got := DefaultFilters().Apply(in).Text
		if strings.Contains(got, secret) {
			t.Errorf("%s\n from %s", got, in)
		}
		if strings.Contains(strings.ReplaceAll(got, `\`, ""), `"city":"Lima"`) {
			kept++
		}
	}
	if kept < all*98/100 {
		t.Errorf("the city stays in %d of %d texts", kept, all)
	}
}

// A field next to a user belongs to the kind that its name says.
func TestKindsBesideUsers(t *testing.T) {
	for field, want := range map[string]Kinds{`"p":"Tulip4821"`: Passwords, `"otp":"482193"`: Codes, `"cvv":"1234"`: Bank, `"seed":"abandon1"`: Wallets, `"api_token":"q8Zr4LmX2vTn7KpW"`: Keys, `"api_key":"qZTr_PaBcDkGvQfW"`: Keys, `"wallet_key":"qZTr_PaBcDkGvQfW"`: Wallets} {
		text := `{"user":"bob",` + field + `,"city":"Lima"}`
		if got := DefaultFilters().WithKinds(AllKinds &^ want).Apply(text); got.Text != text {
			t.Errorf("%s became %s without %v", text, got.Text, want.Names())
		}
		if got := DefaultFilters().WithKinds(want | Passwords).Apply(text); got.Secrets != 1 {
			t.Errorf("%s became %s with %v", text, got.Text, want.Names())
		}
	}
}

// In broken JSON, strings can go on behind the one around them. There must not be
// more ways to read them with each.
func TestBrokenJSONIsCheap(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	parts := []string{`"`, `"`, `'`, `'`, `\"`, `\"`, `\'`, `{`, `{`, `{`, `{`, `[`, `,`, `:`, "a"}
	most := 0
	for range 3000 {
		var b strings.Builder
		for b.Len() < 2000 {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		n := 0
		fields(b.String(), 0, 1024, func(string, span, int) {
			if n++; n > 1e6 {
				panic("too many values: " + b.String())
			}
		})
		most = max(most, n)
	}
	if most > 4000 {
		t.Errorf("%d values in 2,000 bytes", most)
	}
	begin := time.Now()
	DefaultFilters().Apply(`{"user":{` + strings.Repeat(`"{'{\"{''{`, 40) + `}}`)
	if d := time.Since(begin); d > time.Second {
		t.Errorf("takes %s", d)
	}
}

// A quote or an apostrophe too much must not hide the next user from the filter.
func TestUserBehindStrayQuote(t *testing.T) {
	const password = "Pass123!"
	alice := `{"user":"alice","n":"it's","p":"` + password + `"}`
	for _, between := range []string{`},"`, `},'`, `},don't,`, `,"n":"it"s"},`, `},"x,`, `},\"`, "},`", `,"n":"5" pipe"},`, `}"`, `,"log":"{"}",`, `},'{}`, `},'{}"x":1,`, `},'[]{},`} {
		for _, users := range []int{1, 2, 3, 200} {
			s := strings.Repeat(`{"user":"bob"`+between, users) + alice
			if got := DefaultFilters().Apply(s).Text; strings.Contains(got, password) {
				t.Errorf("%d users and %q: the password is left", users, between)
			}
		}
	}
}

// The value can be JSON in a string, which was read without its key before.
func TestStringBehindStrayQuote(t *testing.T) {
	const password = "Pass123!"
	for _, front := range []string{`{"user":"bob","n":"it"s"},`, `{"user":"bob"},"`, `{"user":"bob"},don't,`, ``} {
		for _, value := range []string{`{k:` + password + `}`, `{p:1,k:` + password + `}`, `{p:{x:1},k:` + password + `}`, `{\"p\":{\"pw\":\"{p:1}\"},\"k\":\"` + password + `\"}`, `{\"k\":\"` + password + `\"}`, `{` + strings.Repeat(`\"id\":1,\"n\":\"a\",`, 20) + `\"k\":\"` + password + `\"}`} {
			for _, field := range []string{"p", "creds"} {
				s := front + `{"user":"alice","` + field + `":"` + value + `"}`
				if strings.Contains(DefaultFilters().Apply(s).Text, password) {
					t.Errorf("the password is left in %s", s)
				}
			}
		}
	}
}

// A password in the object of another credential is still a password.
func TestPasswordsInObjects(t *testing.T) {
	const password = "Pass123!"
	for _, of := range []string{"token", "cvv", "otp", "seed"} {
		for _, s := range []string{`{"user":"bob","` + of + `":{"p":"` + password + `"}}`, `{"user":"bob","` + of + `":{"user":"alice","p":"` + password + `"}}`} {
			if strings.Contains(DefaultFilters().WithKinds(Passwords).Apply(s).Text, password) {
				t.Errorf("the password is left in %s", s)
			}
		}
	}
	if s := `{"user":"bob","p":{"id":"a1","key":"` + password + `"}}`; strings.Contains(DefaultFilters().WithKinds(Passwords).Apply(s).Text, password) {
		t.Errorf("the password is left in %s", s)
	}
}

// What was read for a user isn't read again for the next ones.
func TestFieldsAreReadOnce(t *testing.T) {
	for _, unit := range []string{`{"user":"bob"},`, `"user":"b",\"user\":\"`, `"user":"b","p":["a",`, `{"user":{"p":{"a":"b",`, `{"user":"bob"},"`, `"user":"b",\"p\":\"`, `"p":"{'k':'a',`,
		`{"user":"a","p":{` + strings.Repeat(`"a":"x\"user\":1,\"p\":{",`, 70) + strings.Repeat(`"b":"a1!",`, 180) + `"c":1}},`,
		`{"user":"0"},'{` + strings.Repeat(`"user":"a"\\\\\'{`, 30) + strings.Repeat(`p:a1!,`, 78) + `' `} {
		text := strings.Repeat(unit, 1+20000/len(unit))
		n := 0
		r := fieldReader{text: text, seen: make(marks, len(text)), do: func(string, bool, bool, bool, span, int) { n++ }, wanted: func(key string) (value, all bool) {
			return key == "p", key == "p"
		}}
		for i := range text {
			if strings.HasPrefix(text[i:], ":") {
				limit := min(len(text), i+1+4096)
				r.read(i+1, limit, limit+1024, false)
			}
		}
		if n > len(text) {
			t.Errorf("%q: %d values in %d bytes", unit, n, len(text))
		}
	}
}
