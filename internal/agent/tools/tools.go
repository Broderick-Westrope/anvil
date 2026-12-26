package tools

import (
	"bytes"
	"cmp"
	"context"
	"html/template"
	"os/exec"
	"testing"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

type (
	sessionIDContextKey  string
	messageIDContextKey  string
	supportsImagesKey    string
	modelNameKey         string
	skillLoadBaselineKey string
)

const (
	// SessionIDContextKey is the key for the session ID in the context.
	SessionIDContextKey sessionIDContextKey = "session_id"
	// RootSessionIDContextKey is the key for the ID of the top-level session
	// that a subagent session descends from.
	RootSessionIDContextKey sessionIDContextKey = "root_session_id"
	// MessageIDContextKey is the key for the message ID in the context.
	MessageIDContextKey messageIDContextKey = "message_id"
	// SupportsImagesContextKey is the key for the model's image support capability.
	SupportsImagesContextKey supportsImagesKey = "supports_images"
	// ModelNameContextKey is the key for the model name in the context.
	ModelNameContextKey         modelNameKey         = "model_name"
	SkillLoadBaselineContextKey skillLoadBaselineKey = "skill_load_baseline"
)

type SkillLoadBaseline struct {
	Mode     string
	Name     string
	Location string
	Resolved bool
}

func WithSkillLoadBaseline(ctx context.Context, b SkillLoadBaseline) context.Context {
	return context.WithValue(ctx, SkillLoadBaselineContextKey, b)
}

func GetSkillLoadBaseline(ctx context.Context) (SkillLoadBaseline, bool) {
	b, ok := ctx.Value(SkillLoadBaselineContextKey).(SkillLoadBaseline)
	return b, ok
}

// getContextValue is a generic helper that retrieves a typed value from context.
// If the value is not found or has the wrong type, it returns the default value.
func getContextValue[T any](ctx context.Context, key any, defaultValue T) T {
	value := ctx.Value(key)
	if value == nil {
		return defaultValue
	}
	if typedValue, ok := value.(T); ok {
		return typedValue
	}
	return defaultValue
}

// GetSessionFromContext retrieves the session ID from the context.
func GetSessionFromContext(ctx context.Context) string {
	return getContextValue(ctx, SessionIDContextKey, "")
}

// GetRootSessionFromContext retrieves the top-level session ID from the
// context.
func GetRootSessionFromContext(ctx context.Context) string {
	return getContextValue(ctx, RootSessionIDContextKey, "")
}

// RootSessionOrCurrent returns the top-level session ID from the context,
// or the current session's when none is set (outside subagents).
func RootSessionOrCurrent(ctx context.Context) string {
	return cmp.Or(GetRootSessionFromContext(ctx), GetSessionFromContext(ctx))
}

// GetMessageFromContext retrieves the message ID from the context.
func GetMessageFromContext(ctx context.Context) string {
	return getContextValue(ctx, MessageIDContextKey, "")
}

// GetSupportsImagesFromContext retrieves whether the model supports images from the context.
func GetSupportsImagesFromContext(ctx context.Context) bool {
	return getContextValue(ctx, SupportsImagesContextKey, false)
}

// GetModelNameFromContext retrieves the model name from the context.
func GetModelNameFromContext(ctx context.Context) string {
	return getContextValue(ctx, ModelNameContextKey, "")
}

// PermissionDeniedPrefix starts the content of every permission denied
// tool response.
const PermissionDeniedPrefix = "Permission denied"

// unattendedDenialAdvice follows an unattended denial: the turn goes on,
// so the agent must be told to drop the step rather than find a way past
// the rule.
const unattendedDenialAdvice = "Don't try another way to do this. Carry on with the rest of the task without it, and list it as blocked in your final report."

// NewPermissionDeniedResponse returns a tool response for a denied
// request, including its reason when it has one. It stops the turn so the
// agent doesn't retry what the user refused, except for an unattended
// denial, where nobody refused anything and stopping would end the run.
func NewPermissionDeniedResponse(denied permission.RequestResult) fantasy.ToolResponse {
	msg := PermissionDeniedPrefix
	if denied.Reason != "" {
		msg = PermissionDeniedPrefix + ": " + denied.Reason
	}
	if denied.Unattended {
		msg += ". " + unattendedDenialAdvice
	}
	resp := fantasy.NewTextErrorResponse(msg)
	resp.StopTurn = !denied.Unattended
	return resp
}

// requestPermission asks permissions to approve req. It reports granted
// only when the user approved. Otherwise the caller returns the response
// and error as they are: a denial is a [NewPermissionDeniedResponse] with
// a nil error, and a failed request is a zero response with its error.
func requestPermission(ctx context.Context, permissions permission.Service, req permission.CreatePermissionRequest) (fantasy.ToolResponse, bool, error) {
	p, err := permissions.Request(ctx, req)
	if err != nil {
		return fantasy.ToolResponse{}, false, err
	}
	if !p.Granted {
		return NewPermissionDeniedResponse(p), false, nil
	}
	return fantasy.ToolResponse{}, true, nil
}

// ghAvailable indicates whether the `gh` CLI is available on PATH.
var ghAvailable = func() bool {
	if testing.Testing() {
		return false
	}
	_, err := exec.LookPath("gh")
	return err == nil
}()

// toolDescriptionData is the common data structure for tool description templates.
type toolDescriptionData struct {
	GhAvailable bool
}

// renderToolDescription renders a tool description template with the given data.
func renderToolDescription(tmpl *template.Template) string {
	data := toolDescriptionData{
		GhAvailable: ghAvailable,
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		panic("failed to execute tool description template: " + err.Error())
	}
	return out.String()
}

// renderTemplate renders a Go template with the given data.
func renderTemplate(tmpl *template.Template, data any) string {
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		panic("failed to execute tool description template: " + err.Error())
	}
	return out.String()
}
