package mrkdwn_test

import (
	"fmt"

	"github.com/aurimasniekis/go-x/slack/mrkdwn"
)

// A model's answer goes to Slack as mrkdwn, and a mention inside it stays text.
func ExampleFromMarkdown() {
	out := mrkdwn.FromMarkdown("## Done\n\n**2 tests** fail, see [the log](https://example.com/log).\n\n- <!channel>\n- [click](javascript:alert(1))")
	fmt.Println(out)
	// Output:
	// *Done*
	//
	// *2 tests* fail, see <https://example.com/log|the log>.
	//
	// • &lt;!channel&gt;
	// • click
}

// Text that is not Markdown is escaped before it is put into a message that
// the application writes itself.
func ExampleEscape() {
	title := "<!here> R&D"
	fmt.Println("*New ticket:* " + mrkdwn.Escape(title))
	// Output: *New ticket:* &lt;!here&gt; R&amp;D
}

// A long body is sent as several messages; a code block that is cut is closed
// and reopened.
func ExampleSplit() {
	body := mrkdwn.FromMarkdown("Result:\n\n```\nfirst line\nsecond line\n```")
	for i, part := range mrkdwn.Split(body, 20) {
		fmt.Printf("%d: %q\n", i+1, part)
	}
	// Output:
	// 1: "Result:"
	// 2: "```\nfirst line\n```"
	// 3: "```\nsecond line\n```"
}

// A received message becomes Markdown, with names looked up by the
// application.
func ExampleToMarkdown() {
	name := func(kind, id string) string {
		if kind == mrkdwn.KindUser && id == "U123" {
			return "alice"
		}
		return "" // keeps the label, or the ID
	}
	in := "<@U123> please *review* <https://example.com/pr/1|the change> in <#C456|dev>"
	fmt.Println(mrkdwn.ToMarkdown(in, name))
	// Output: @alice please **review** [the change](https://example.com/pr/1) in #dev
}
