package headless

// WithResumeSessionAt resumes only up to the assistant message with the
// given UUID (--resume-session-at), together with WithResume.
//
// Experimental: the flag is undocumented; the official SDKs send it.
func WithResumeSessionAt(messageUUID string) Option {
	return func(c *config) { c.resumeSessionAt = messageUUID }
}

// WithResumeDropsTurn declares that resuming drops an unfinished turn
// (--resume-drops-turn).
//
// Experimental: the flag is undocumented; the official SDKs send it.
func WithResumeDropsTurn(value string) Option {
	return func(c *config) { c.resumeDropsTurn = &value }
}

// WithAwaitInitialize makes the CLI read the initialize request before
// anything else, so that hooks are registered before a resumed session
// re-runs a deferred tool call (--await-initialize).
//
// Experimental: the flag is undocumented; the official SDKs send it with
// their bundled CLI only.
func WithAwaitInitialize() Option {
	return func(c *config) { c.awaitInitialize = true }
}

// WithThinking turns adaptive thinking on or thinking off (--thinking).
//
// Experimental: the flag is undocumented; the official SDKs send it.
func WithThinking(t Thinking) Option {
	return func(c *config) { c.thinking = t }
}

// WithMaxThinkingTokens sets the thinking budget in tokens
// (--max-thinking-tokens). n < 1 is invalid.
//
// Experimental: the flag is undocumented; the official SDKs send it.
func WithMaxThinkingTokens(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.invalid("max thinking tokens %d", n)
			return
		}
		c.maxThinkingTokens = n
	}
}

// WithThinkingDisplay sets how thinking is shown, such as "summarized"
// (--thinking-display).
//
// Experimental: the flag is undocumented; the official SDKs send it.
func WithThinkingDisplay(display string) Option {
	return func(c *config) { c.thinkingDisplay = display }
}

// WithTaskBudget sets a total token budget for the task (--task-budget).
// n < 1 is invalid.
//
// Experimental: the flag is undocumented; the official SDKs send it.
func WithTaskBudget(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.invalid("task budget %d", n)
			return
		}
		c.taskBudget = n
	}
}
