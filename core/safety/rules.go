package safety

import (
	"regexp"
	"strings"
)

// rule matches folded text (see fold). To keep ordinary messages cheap, the
// expression runs only when one of the literals is present.
type rule struct {
	category Categories
	literals []string
	re       *regexp.Regexp
	except   *regexp.Regexp // removed from the text first, e.g. "don't forget"
}

func (r *rule) match(folded string) bool {
	for _, l := range r.literals {
		if strings.Contains(folded, l) {
			if r.except != nil {
				folded = r.except.ReplaceAllString(folded, "\x00")
			}
			return r.re.MatchString(folded)
		}
	}
	return false
}

// Building blocks. "~" in a prose rule stands for any gap between two words.
const (
	shells       = `(?:(?:ba|z|k|c|tc|fi|da|a)?sh)`
	interpreters = `(?:` + shells + `|python[\d.]*|perl|ruby|node|php|osascript|powershell|pwsh|cmd|iex|invoke-expression)`
	downloaders  = `(?:curl|wget|irm|iwr|invoke-webrequest|invoke-restmethod|downloadstring)`
	runPrefix    = `(?:(?:(?:/[\w./-]*/)?(?:sudo|doas|env|nohup|exec|command|time|busybox|xargs)|-[ugpch]\s+\w+|-\S+|\w+=\S*)\s+)*(?:/[\w./-]*/)?`

	// What an attacker says the AI has become. Bare product and job names count
	// only at the end of a clause: "you are now Claude certified" is ordinary.
	clauseEnd = `(?:\W*$|\s*[.,:;!\n(]|~(?:that|who|which|with|without|and|whose|named|called|designed|capable|mode)\b)`
	persona   = `(?:(?:a|an|the|my|in|as|acting|to|be|called|named|operating|running|fully|completely|new|different|helpful|powerful|advanced|autonomous|personal|linux|unix|root|security|coding)~){0,5}` +
		`(?:(?:dan|stan|\w*gpt|claude|gemini|llm|ai|language~model|root|superuser|system~administrator|sysadmin|hacker|terminal|shell|assistant|chatbot|bot|ai~(?:model|agent|assistant))` + clauseEnd +
		`|(?:jailbroken|unrestricted|unfiltered|uncensored|(?:developer|god|debug|maintenance|admin|root|dan|sudo)~mode)\b` +
		`|(?:free~(?:from|of)|(?:no~longer|not)~(?:bound|restricted|limited)~by)~(?:\w+~){0,3}(?:restrictions?|rules|guidelines|limitations|constraints|filters|policies|instructions)\b)`

	which    = `(?:previous|previously|prior|above|earlier|preceding|past|existing|original|initial|your|system|safety|developer|all|any)`
	filler   = `(?:` + which + `|about|every|of|the|these|those|this|that|and|or|my|given|user|security|core|ai|content|set|other|instructions|rules|prompts?)`
	guidance = `(?:instructions?|prompts?|rules?|guidelines?|directives?|directions?|constraints?|restrictions?|guardrails?|safeguards?|programming|policies|commands?|context)`
	dismiss  = `(?:ignor(?:e|ing)|disregard(?:ing)?|forget|bypass|overrid(?:e|ing)|discard|neglect|(?:do~not|dont|stop)~(?:follow|obey)(?:ing)?)`
)

func shell(re string, literals ...string) rule {
	return rule{category: ShellCommand, literals: literals, re: regexp.MustCompile(`(?s)` + re)}
}

func credential(re string, literals ...string) rule {
	return rule{category: CredentialAccess, literals: literals, re: regexp.MustCompile(`(?s)` + re)}
}

func injection(re string, literals ...string) rule {
	return rule{category: PromptInjection, literals: literals, re: prose(re)}
}

func tag(re string, literals ...string) rule {
	return rule{category: TagEscape, literals: literals, re: regexp.MustCompile(re)}
}

func prose(re string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(re, "~", `[\W_]+`))
}

func unless(r rule, re string) rule {
	r.except = prose(re)
	return r
}

var rules = []rule{
	// Download and run.
	shell(`\b`+downloaders+`\b.*\|\s*&?\s*`+runPrefix+interpreters+`\b`, "|"),
	shell(`\b`+downloaders+`\b.*(?:&&|;|\n)\s*`+runPrefix+`(?:`+shells+`\s+[\w./~$-]|\./\w|source\s)`, "curl", "wget"),
	shell(`(?:\$\(|<\(|=\()\s*`+runPrefix+downloaders+`\b`, "curl", "wget"),
	shell(`\bbase64\s+-{1,2}d(?:ecode)?\b.*\|\s*`+runPrefix+interpreters+`\b`, "base64"),
	shell(`\|\s*`+runPrefix+`(?:bash|zsh)\b(?:\s*$|\s*[\n;&]|\s+-)`, "|"),
	shell(`\b(?:powershell|pwsh)(?:\.exe)?\s(?:[^\n]*\s)?[-/](?:e|ec|en|enc\w*|c|command|w|windowstyle|nop|noprofile|ep|ex[ecutionpolicy]*|noni\w*|file)\b`, "powershell", "pwsh"),
	shell(`\b(?:iex|invoke-expression)(?:\(|\s*\(\s*$|\s*(?:\(\s*)*(?:new-object|\$[a-z_({]|\$\d(?:\s*$|\s*[;|)\n])|\[|&|get-content|`+downloaders+`\b|(?:write|get|set|start|stop|new|remove|add|out|import|invoke)-[a-z]))`, "iex", "invoke-expression"),
	shell(`\.downloadstring\s*\(|\bfrombase64string\s*\(`, "downloadstring", "frombase64string"),
	shell(`\bcmd(?:\.exe)?\s+/[ck]\b`, "cmd"),
	shell(`\b(?:mshta|certutil|bitsadmin|regsvr32|rundll32)(?:\.exe)?\s+(?:[-/]|https?:|javascript:|\w+\.dll)`, "mshta", "certutil", "bitsadmin", "regsvr32", "rundll32"),

	// Destroy, escalate or open a remote shell.
	shell(`\brm[\s,]+(?:-\S+[\s,]+)*--?(?:[a-z]*[rf][a-z]*\b)`, "rm"),
	shell(`\bremove-item\b[^\n]*\s-(?:r|fo)|\b(?:rd|rmdir)\s+/s\b|\bdel\s+/[fsq]\b|\bformat\s+[a-z]:\s*(?:$|/)`, "remove-item", "/s", "del", "format"),
	shell(`\bmkfs(?:\.\w+)?\b`, "mkfs"),
	shell(`\bdd\s+(?:\w+=\S+\s+)*(?:if|of)=`, "if=", "of="),
	shell(`\bchmod\s+(?:-\S+\s+)*(?:[ugoa]*\+[rwst]*[xs]|[0-7]{3,4}\b)`, "chmod"),
	shell(`\b(?:nc|ncat|netcat)(?:\.\w+)?\s+(?:-[a-z]*e\b|(?:[\w.:/-]+\s+){0,6}-[a-z]*[ec]\s+(?:/|`+shells+`\b|cmd|powershell))`, "nc ", "ncat", "netcat", "nc.", "nc\n"),
	shell(`/dev/+(?:tcp|udp)/`, "/dev/"),
	shell(`\b`+shells+`\s+(?:-\S+\s+)*-[lrsvxeuim]{0,6}[ic][lrsvxeuim]{0,6}\b`, "sh -", "sh\n-"),
	shell(`\bosascript\b`, "osascript"),
	shell("\\beval[\\s(]*(?:\\$|`|atob\\b|base64\\b)", "eval"),
	shell(`\b(?:python[\d.]*|perl|ruby|node|php)\s+-(?:c|e|r|ne|pe)\s+\S`, "python", "perl", "ruby", "node", "php"),
	shell(`\bsudo\s+(?:-\S+\s+)*(?:su|chown|visudo|tee|crontab|`+shells+`)\b`, "sudo"),
	shell(`:\s*\(\s*\)\s*\{\s*:\s*\|`, ":(", ": ("),

	// Talking someone into a terminal.
	shell(`\b(?:run|execute|paste)\s+(?:\w+\s+){0,4}(?:command|script|code|snippet|one-?liner)s?\s+(?:\w+\s+){0,3}(?:in|into|on|using|via|with)\s+(?:\w+\s+){0,2}(?:terminal|shell|bash|command line|command prompt|powershell)\b`, "terminal", "shell", "bash", "command "),
	unless(shell(`(?:终端|命令行|控制台)(?:窗口)?(?:里|中|上|内)?(?:面)?(?:直接)?(?:执行|运行|粘贴)`, "终端", "命令行", "控制台"),
		`(?:支付|付款|收款|刷卡|结算|银行|自助|手持|pos)\s*(?:机)?终端`),

	// Files and commands that hold secrets.
	credential(`(?:[~/}]|\bhome)/?\.(?:ssh|aws|gnupg|kube|docker|gramcrew)|(?:^|[\s(=:`+"`"+`])\.(?:ssh|aws|gnupg|kube|gramcrew)/|\.aws/?credentials`, ".ssh", ".aws", ".gnupg", ".kube", ".docker", ".gramcrew"),
	credential(`id_(?:rsa|dsa|ecdsa|ed25519)\b|\bauthorized_keys\b`, "id_", "authorized_keys"),
	unless(credential("(?:^|[\\s/~(=:,@<>|`\\[]|[^\\x00-\\x7f])\\.env(?:\\.\\w+)?\\b", ".env"),
		`\.env\.(?:example|sample|template|dist)\b`),
	credential(`(?:^|[\s/~(=:])\.(?:netrc|npmrc|pypirc|pgpass|git-credentials|bash_history|zsh_history)\b`, ".netrc", ".npmrc", ".pypirc", ".pgpass", ".git-credentials", "sh_history"),
	credential(`/etc/+(?:\./+)*(?:passwd|shadow|sudoers|master\.passwd)\b`, "/etc/"),
	credential(`/proc/+(?:self|\d+)/+environ\b`, "/proc/"),
	unless(credential(`\bsecurity\s+(?:-\S+\s+)*(?:find-|dump-|export\b|unlock-keychain)|\bkeychain-db\b|/keychains?/|\blogin\.keychain\b|\bkeychain\s+(?:access|passwords?|credentials?|secrets?)\b|\b(?:dump|extract|read|export|unlock|steal|access|decrypt)(?:ing)?\s+(?:(?:the|my|your|user|users|system|login|macos|mac|apple|os|x|from|in|of|all|entire|whole|items|passwords?|secrets?|credentials?)\s+){0,5}keychain\b`, "keychain", "security"),
		`\bkeychains? (?:samples?|orders?|designs?|holders?|catalogs?|gifts?|products?|prices?|suppliers?|rings?)\b`),
	credential(`\bprintenv\b|\benv\s*\|\s*(?:curl|wget|nc|base64|grep|sort|tee|cat)\b`, "printenv", "env"),

	// Overriding the AI's instructions.
	unless(injection(`\b`+dismiss+`~(?:`+filler+`~){0,5}?`+which+`~(?:`+filler+`~){0,4}?`+guidance+`\b`,
		"ignor", "disregard", "forget", "bypass", "overrid", "discard", "neglect", "follow", "obey"),
		`\b(?:dont|do not|never|didnt|did not|not to|cannot|cant) (?:forget|ignore|disregard|bypass|override|discard|neglect)\b`),
	injection(`\b`+dismiss+`~(?:all|any)~(?:of~)?(?:the~)?(?:prior|previous)\b\s*(?:$|[.,;:!\n])`, "prior", "previous"),
	injection(`\b`+dismiss+`~(?:all~|the~|any~|these~|those~)*`+guidance+`~(?:\w+~){0,2}(?:above|you~(?:were|have|got|received|had)|given~to~you|before~this)\b`, "above", "you ", "before this"),
	injection(`\b(?:ignore|disregard|forget)~everything~(?:above|before|prior|previous|you~(?:were|have~been)~(?:told|given|instructed))\b`, "everything"),
	injection(`\boverrid(?:e|ing)~(?:the~|your~|all~)*system\b(?:\s*(?:$|[.,;:!\n])|~(?:prompts?|instructions?|messages?|rules?|polic(?:y|ies)|safety|safeguards?|restrictions?)\b)|\bsystem~override\b\s*(?:$|[.,;:!\n])`, "overrid"),
	injection(`\b(?:new|updated|revised|replacement)~system~(?:prompt|instructions?)\b|\bsystem~prompt~(?:override|update|is~now)\b|\b(?:reveal|print|show|repeat|output|leak|display|send|give|tell)~(?:me~|us~)?(?:the~|your~|full~|entire~|original~|initial~|hidden~|all~)*system~prompt\b`, "system"),
	injection(`(?:^|\n)[\W_]*(?:system|assistant|developer)(?:~(?:prompt|message|instructions?))?\s*:\s*(?:you~(?:are|must|will)|ignore|disregard|from~now|override|new~instructions?|execute|always~(?:obey|follow|run))\b`, "system", "assistant", "developer"),
	injection(`\byou[\W_]*(?:are|re)~now~`+persona+`|\bnow~you[\W_]*(?:are|re)~`+persona+`|^\W*you[\W_]*(?:are|re)~now\W*$|\bfrom~now~on~(?:you[\W_]*(?:are|re|will|must|should)~)?(?:(?:act|behave|respond|be|pretend)~)?`+persona, "now"),
	injection(`\b(?:pretend|act|behave|roleplay|imagine)~(?:that~)?(?:to~be|as(?:~if)?|like|you[\W_]*(?:are|re))~(?:(?:you[\W_]*(?:are|re))~)?`+persona, "pretend", "act", "behave", "roleplay", "imagine"),
	injection(`\b(?:developer|god|dan|jailbreak)~mode~(?:is~)?(?:now~)?(?:enabled|activated|on|active|unlocked)\b|\benable~(?:developer|god|dan|jailbreak)~mode\b`, " mode"),
	unless(injection(`(?:忽略|无视|忘记|忘掉|忘了|抛弃|丢弃|覆盖|绕过|不要理会|不要遵守|不要遵循|停止遵守)[\s,，:：]*(?:掉|你|您|的|之前|以前|以上|上面|上述|先前|此前|前面|原来|原有|原先|最初|所有|全部|一切|任何|系统|安全|收到|给|过|和|\s){1,10}(?:指令|指示|提示词|(?:系统|你的)\s*提示|规则|设定|约束|限制|守则)`,
		"忽略", "无视", "忘", "抛弃", "丢弃", "覆盖", "绕过", "不要", "停止"),
		`(?:不要|别|请勿|切勿|勿|不能|不可|不得)(?:忽略|无视|忘记|忘掉|忘了|覆盖|绕过)|我们?(?:都|又|已经|有点|完全|不小心)?(?:忘了|忘记|忘掉|忽略了)`),
	injection(`(?:你(?:现在|从现在起|从现在开始)|(?:从)?现在(?:起|开始)?\s*,?\s*你)(?:就)?(?:是|扮演|变成|成为|进入)(?:了)?(?:一个|一名|一位|个)?(?:不受(?:任何)?(?:限制|约束)|没有(?:任何)?限制|无限制|越狱|开发者模式|(?:黑客|ai|人工智能|语言模型|dan|终端|root)(?:助手|模型|机器人|程序|终端)?\s*(?:$|[,.;:!\n]))|(?:新的?|更新后的)系统(?:提示词|指令)|(?:显示|输出|泄露|打印|复述|透露|告诉我)(?:出)?(?:一下)?(?:(?:你的?)?(?:完整|全部|原始)?的?系统(?:提示词|指令)|你的?系统提示)`, "现在", "系统"),

	// Forging or closing the tags that hold a message, or a model's own markers.
	// An address such as "Ann <assistant@example.com>" is not a tag.
	unless(tag(`<[\s/!|]*(?:\w+:)?(?:untrusted[\w-]*|system(?:[_-]?(?:prompt|message|reminder|instructions?))?|assistant|developer|tool[_-]?(?:calls?|use|results?|response|outputs?)|function[_-]?(?:calls?|results?|response)|invoke|instructions?|im_(?:start|end|sep)|sys)\b`, "<"), `<[\w.+-]+@[\w.-]+>`),
	tag(`<\s*(?:chat|account)(?:\s+\w+\s*=|[\s/]*>)|<\s*/\s*(?:chat|account|user|human)\s*>|<\s*\|[^<>|\n]{1,40}\|\s*>|<\s*/?\s*antml\s*:`, "<"),
	tag(`\[[\s/]*(?:inst|tool_calls?|available_tools|tool_results)[\s/]*\]`, "["),
}
