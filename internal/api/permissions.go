package api

// PermissionAnswerResult is permission.answer's result. RuleError is set
// when allow_session or allow_forever couldn't save a rule; the prompt was
// still allowed once.
type PermissionAnswerResult struct {
	RuleError string `json:"rule_error,omitempty"`
}
