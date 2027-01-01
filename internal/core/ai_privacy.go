package core

// aiPrivacyRow is what one company says, in its own policy, it does with what it is sent.
// Where the page read says nothing, the row says so.
type aiPrivacyRow struct {
	Name, Training, Kept, Agreement string
	// Policy is the company's own page, and Terms the page with its agreement when that is
	// another one.
	Policy, Terms string
}

// aiPrivacyRead is the day every page below was last read. Read them again before
// changing either.
const aiPrivacyRead = "January 1, 2027"

const (
	pageSilent  = "Their page doesn't say"
	anthropicAt = "https://code.claude.com/docs/en/data-usage"
	openAIAt    = "https://openai.com/enterprise-privacy/"
	googleAt    = "https://ai.google.dev/gemini-api/terms"
	copilotAt   = "https://docs.github.com/en/copilot/how-tos/manage-your-account/manage-policies"
)

// aiPrivacy lists the companies' own claims, in the order of the alphabet. The owner's
// ruling of January 1, 2027: Togavsu vouches for none of them, so nothing here rates,
// groups or recommends one.
func aiPrivacy() []aiPrivacyRow {
	return []aiPrivacyRow{
		{Name: "ChatGPT: a personal plan", Training: "Yes, unless you opt out", Kept: pageSilent, Agreement: pageSilent, Policy: "https://openai.com/policies/how-your-data-is-used-to-improve-model-performance/"},
		{Name: "ChatGPT: API key, Business or Enterprise", Training: "No", Kept: "30 days for a key. On a plan, you choose", Agreement: "If you ask for it", Policy: openAIAt},
		{Name: "Claude: API key, Team or Enterprise", Training: "No, unless you opt in", Kept: "30 days", Agreement: "Part of their terms", Policy: anthropicAt, Terms: "https://www.anthropic.com/legal/commercial-terms"},
		{Name: "Claude: Free, Pro, Max or Ultra", Training: "Yes, if that setting is on", Kept: "30 days, or 5 years with that setting on", Agreement: pageSilent, Policy: anthropicAt},
		{Name: "Gemini: free API key", Training: "Yes, and people may read it", Kept: pageSilent, Agreement: pageSilent, Policy: googleAt},
		{Name: "Gemini: paid API key", Training: "No", Kept: "A limited time, they don't say how long", Agreement: "Part of their terms", Policy: googleAt},
		{Name: "GitHub Copilot: Business or Enterprise", Training: "No", Kept: pageSilent, Agreement: "Yes, their Data Protection Agreement", Policy: copilotAt},
		{Name: "GitHub Copilot: Free, Pro or Max", Training: "Yes, unless you opt out", Kept: pageSilent, Agreement: pageSilent, Policy: copilotAt},
		{Name: "Google sign-in, personal", Training: "Yes, unless you switch it off, and people may read it", Kept: "Until you ask them to delete it", Agreement: pageSilent, Policy: "https://www.antigravity.google/terms"},
		{Name: "Grok: a personal plan", Training: "Yes, unless you opt out", Kept: pageSilent, Agreement: pageSilent, Policy: "https://spacexsi.com/legal/x-subscription-terms-of-service"},
		{Name: "Grok: API key", Training: "No, unless you allow it", Kept: "30 days", Agreement: "Part of their terms, with Zero Data Retention on", Policy: "https://docs.grok.com/developers/faq/security", Terms: "https://spacexsi.com/legal/data-processing-addendum"},
		{Name: "NVIDIA: trial key", Training: "Yes, and their terms bar confidential information", Kept: "30 days for some services", Agreement: pageSilent, Policy: "https://assets.ngc.nvidia.com/products/api-catalog/legal/NVIDIA%20API%20Trial%20Terms%20of%20Service.pdf"},
		{Name: "OpenCode's own models", Training: "No, except some free ones", Kept: "Nothing for most, up to 55 days for some", Agreement: pageSilent, Policy: "https://opencode.ai/docs/zen"},
		{Name: "OpenRouter", Training: "Depends on the model", Kept: "Nothing, once you turn on Zero Data Retention there", Agreement: pageSilent, Policy: "https://openrouter.ai/docs/guides/features/zdr.md"},
	}
}
