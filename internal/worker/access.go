package worker

// BillingMode labels how a provider account is billed.
type BillingMode string

const (
	BillingUnknown BillingMode = "unknown"
	BillingChatGPT BillingMode = "chatgpt_plan"
	BillingAPI     BillingMode = "api"
	// BillingCopilot marks GitHub Copilot billed in GitHub AI Credits.
	BillingCopilot BillingMode = "copilot_ai_credits"
)

// Access describes the verified provider account a session uses.
type Access struct {
	BillingMode  BillingMode
	CredentialID string
}
