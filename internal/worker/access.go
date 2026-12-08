package worker

// BillingMode labels how a provider account is billed.
type BillingMode string

const (
	BillingUnknown BillingMode = "unknown"
	BillingChatGPT BillingMode = "chatgpt_plan"
	BillingAPI     BillingMode = "api"
)

// Access describes the verified provider account a session uses.
type Access struct {
	BillingMode  BillingMode
	CredentialID string
}
