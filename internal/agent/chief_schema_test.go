package agent

import (
	"reflect"
	"testing"

	"charm.land/fantasy/schema"
	"github.com/stretchr/testify/require"
)

// The schema generator reads only `description` tags, so a `jsonschema`
// tag would send the chief's and the task tool's parameters to the model
// without descriptions.
func TestToolParametersReachTheModelDescribed(t *testing.T) {
	t.Parallel()
	params := map[string]any{
		"task":              chiefTaskParams{},
		"ask_chief":         askChiefParams{},
		"question_answer":   questionAnswerParams{},
		"question_propose":  questionProposeParams{},
		"question_dismiss":  questionDismissParams{},
		"question_ask":      questionAskParams{},
		"lead_list":         leadListParams{},
		"lead_close":        leadCloseParams{},
		"session_search":    sessionSearchParams{},
		"session_read":      sessionReadParams{},
		"orchestrator task": TaskParams{},
		"subagent task":     subagentTaskParams{},
	}
	for name, p := range params {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := schema.Generate(reflect.TypeOf(p))
			for field, prop := range s.Properties {
				require.NotEmpty(t, prop.Description, "%s.%s has no description", name, field)
			}
		})
	}
}
