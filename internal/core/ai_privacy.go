package core

// aiPrivacyRow is what one way of connecting an AI does with what it is sent, in the
// provider's own policy. Where the page read says nothing, the row says so.
type aiPrivacyRow struct {
	Name, Training, Kept, Agreement string
	// Policy is the provider's own page.
	Policy string
}

type aiPrivacyGroup struct {
	Title string
	// Fits marks the ones that meet all three checks as the page read words them.
	Fits bool
	Rows []aiPrivacyRow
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

// aiPrivacy lists the choices. The owner's ruling of January 1, 2027: Togavsu calls no
// Anthropic product safe, secure or recommended. Its rows never go in a group that Fits,
// and they give what its own page says as its own words.
func aiPrivacy() []aiPrivacyGroup {
	return []aiPrivacyGroup{
		{Title: "Meet all three", Fits: true, Rows: []aiPrivacyRow{
			{Name: "A model on your own machine", Training: "No", Kept: "Only by you", Agreement: "None needed, nothing leaves"},
			{Name: "ChatGPT with an API key, Business or Enterprise", Training: "No", Kept: "30 days for a key. On a plan, you choose", Agreement: "If you ask for it", Policy: openAIAt},
		}},
		{Title: "Check these first", Rows: []aiPrivacyRow{
			{Name: "Gemini: paid API key", Training: "No", Kept: "A limited time, they don't say how long", Agreement: "Part of their terms", Policy: googleAt},
			{Name: "Grok: API key", Training: "No", Kept: "30 days", Agreement: pageSilent, Policy: "https://docs.grok.com/developers/faq/security"},
			{Name: "GitHub Copilot: Business or Enterprise", Training: "No", Kept: pageSilent, Agreement: pageSilent, Policy: copilotAt},
			{Name: "OpenRouter", Training: "Depends on the model", Kept: "Nothing, once you turn on Zero Data Retention there", Agreement: pageSilent, Policy: "https://openrouter.ai/docs/guides/features/zdr.md"},
			{Name: "OpenCode's own models", Training: "No, except some free ones", Kept: "Nothing for most, up to 55 days for some", Agreement: pageSilent, Policy: "https://opencode.ai/docs/zen"},
			{Name: "Claude: API key, Team or Enterprise", Training: "They say no, unless you opt in", Kept: "They say 30 days", Agreement: pageSilent, Policy: anthropicAt},
		}},
		{Title: "Not for client files", Rows: []aiPrivacyRow{
			{Name: "Gemini: free API key", Training: "Yes, and people may read it", Kept: pageSilent, Agreement: pageSilent, Policy: googleAt},
			{Name: "Google sign-in, personal", Training: "Yes, unless you switch it off", Kept: pageSilent, Agreement: pageSilent, Policy: "https://www.antigravity.google/terms"},
			{Name: "Claude: Free, Pro, Max or Ultra", Training: "They say yes, if that setting is on", Kept: "They say 30 days, or 5 years with that setting on", Agreement: pageSilent, Policy: anthropicAt},
			{Name: "ChatGPT: a personal plan", Training: "Yes, unless you opt out", Kept: pageSilent, Agreement: pageSilent, Policy: "https://openai.com/policies/how-your-data-is-used-to-improve-model-performance/"},
			{Name: "Grok: a personal plan", Training: "Yes, unless you opt out", Kept: pageSilent, Agreement: pageSilent, Policy: "https://spacexsi.com/legal/x-subscription-terms-of-service"},
			{Name: "GitHub Copilot: Free, Pro or Max", Training: "Yes, unless you opt out", Kept: pageSilent, Agreement: pageSilent, Policy: copilotAt},
			{Name: "NVIDIA: trial key", Training: "Yes, and it bars confidential information", Kept: "30 days for some services", Agreement: pageSilent, Policy: "https://assets.ngc.nvidia.com/products/api-catalog/legal/NVIDIA%20API%20Trial%20Terms%20of%20Service.pdf"},
		}},
	}
}
