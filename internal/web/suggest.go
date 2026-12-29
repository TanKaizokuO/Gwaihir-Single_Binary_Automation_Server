package web

import (
	"regexp"
	"strings"
)

// hint pairs a pattern in an error with advice. The first match wins, so the
// special cases come first. Patterns are matched without regard to case.
type hint struct {
	pattern *regexp.Regexp
	advice  string
}

func h(pattern, advice string) hint {
	return hint{regexp.MustCompile(`(?i)` + pattern), advice}
}

var hints = []hint{
	h(`uneven number of matches|matched \d+, .* matched \d+`,
		"The selectors do not find the same number of things, often because some items lack a field. Start every selector from the element that wraps one item, or set “repeat” for a value that occurs once on the page."),
	h(`credential`,
		"Add the credential named in the error on the Credentials page, or correct its name in the options."),
	h(`address is not allowed|private address|loopback`,
		"The address belongs to a private network. If you trust it, add it to the allowed addresses in Settings."),
	h(`status (code )?:?\s*(401|403)|\b(401|403)\b.*(unauthorized|forbidden)`,
		"The site refused access. Check the user name, key or cookie in the options. Some sites also refuse unknown programs: try setting “user_agent”."),
	h(`status (code )?:?\s*(404|410)`,
		"The page is gone or has moved. Open the address in a browser and update “url”."),
	h(`status (code )?:?\s*429|too many requests`,
		"The site asks for fewer requests. Choose a longer schedule."),
	h(`status (code )?:?\s*5\d\d`,
		"The other server had a problem. This often passes on its own; retry later."),
	h(`too many redirects`,
		"The site keeps redirecting, often to a login or cookie page. Open the address in a browser to see where it ends."),
	h(`no such host|lookup .*:`,
		"The host name does not exist, or the server has no working DNS. Check “url” for a typing mistake."),
	h(`connection refused`,
		"Nothing answers at that address. Check the port, and that the other service is running."),
	h(`deadline exceeded|timed? ?out`,
		"The other side took too long. Retry; if it happens often, ask for a smaller page or check the site in a browser."),
	h(`certificate|x509|tls:`,
		"The site's certificate was not accepted. Open the address in a browser: if it warns too, the site must fix it."),
	h(`larger than|too large`,
		"The page is over the size limit. Look for a feed, a search page or an API that returns less."),
	h(`pseudo-class|css:`,
		"This CSS selector is not supported. jQuery extras such as “:first” and “:gt(0)” do not exist here: use “:first-of-type” or “:nth-of-type()”, or an XPath."),
	h(`xpath`,
		"The XPath cannot be used. Try it in the browser's console with $x(\"...\"), then dry run the agent."),
	h(`json ?path`,
		"The JSONPath cannot be read. It must start with $, for example $.items[*].title."),
	h(`regular expression|regex|posix class`,
		"The regular expression is not supported as written. Simplify it, then dry run the agent."),
	h(`liquid|template`,
		"A template in the options is not valid. Look for a missing “}}” or “{% endif %}”."),
	h(`nested too deep|not a json|invalid character|unexpected .*json|xml document|parse html`,
		"The answer is not in the expected format. Open the address and check “type” in the options."),
	h(`smtp|mail server|535`,
		"The mail server did not accept the message. Check it with “Send test mail” in Settings."),
	h(`no space left|disk (is )?full|database or disk is full`,
		"The disk is full. Free some space; runs start again by themselves."),
	h(`steps from its origin|loop`,
		"These agents feed each other in a circle. Remove one of the links, or put a Trigger agent between them that stops repeats."),
	h(`schema|valid json`,
		"The model's answer did not fit “output_schema”. Ask for fewer fields, say in the prompt that only JSON is wanted, or use a larger model."),
	h(`panic`,
		"This is a bug in Gwaihir. Please report it with the log below, after removing anything private."),
}

// suggest finds advice for the text of an error, or "".
func suggest(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	for _, h := range hints {
		if h.pattern.MatchString(text) {
			return h.advice
		}
	}
	return ""
}
