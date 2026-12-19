// Package api holds the wire types of the anvil serve contract: the call
// and event envelopes, error reasons, and the values they carry. It
// imports only the standard library, so the contract changes only when
// this package does, never as a side effect of an internal refactor.
package api

import "encoding/json"

// Protocol is the contract's major version. Additive changes never bump
// it; clients ignore fields, methods, event types and tags they don't
// know.
const Protocol = 1

// Class says how an event may be delivered to a client that has fallen
// behind.
type Class string

const (
	// ClassOrdered events are terminal facts and are never coalesced.
	ClassOrdered Class = "ordered"
	// ClassState events carry an entity's full current value; a lagging
	// client gets only the latest per Key.
	ClassState Class = "state"
	// ClassAppend events grow a part's text; consecutive ones for the same
	// part merge.
	ClassAppend Class = "append"
)

// Event is one entry of the event stream.
type Event struct {
	Seq   string          `json:"seq"`
	Type  string          `json:"type"`
	Class Class           `json:"class"`
	Scope string          `json:"scope"`
	Key   string          `json:"key,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// CallResponse is the body of every /v1/call response.
type CallResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
	// Seq is the cursor after the call's effects were published.
	Seq string `json:"seq"`
}

// Error is a call failure. Reason is stable and machine-readable; Message
// is for people.
type Error struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
	// PID is, for ReasonWrongHost, the process running the session, by
	// which a client can find that process's endpoint.
	PID int `json:"pid,omitempty"`
}

func (e *Error) Error() string { return e.Reason + ": " + e.Message }

// Error reasons.
const (
	ReasonBadRequest         = "bad_request"
	ReasonUnknownMethod      = "unknown_method"
	ReasonNotImplemented     = "not_implemented"
	ReasonInternal           = "internal"
	ReasonNotFound           = "not_found"
	ReasonNotQueued          = "not_queued"
	ReasonSteerDelivered     = "steer_delivered"
	ReasonBusy               = "busy"
	ReasonBranchSummaryInUse = "branch_summary_in_use"
	ReasonAnswerInFlight     = "answer_in_flight"
	ReasonQuestionResolved   = "question_resolved"
	ReasonChiefReadOnly      = "chief_read_only"
	ReasonLeadFinishing      = "lead_finishing"
	ReasonLeadClosed         = "lead_closed"
	ReasonLeafMoved          = "leaf_moved"
	ReasonAlreadyResolved    = "already_resolved"
	ReasonSameHostRequired   = "same_host_required"
	ReasonForbidden          = "forbidden"
	ReasonCancelled          = "cancelled"
	ReasonWrongEndpoint      = "wrong_endpoint"
	ReasonRunningElsewhere   = "running_elsewhere"
	ReasonLeadRunning        = "lead_running"
	ReasonLeadOpenQuestions  = "lead_open_questions"
	ReasonSteerReadOnly      = "steer_read_only"
	ReasonNotOwner           = "not_owner"
	ReasonChiefWindow        = "chief_window"
	ReasonRestarting         = "restarting"
	ReasonWrongHost          = "wrong_host"
	ReasonPreflightFailed    = "preflight_failed"
)

// Info is the body of GET /v1/info.
type Info struct {
	Protocol int      `json:"protocol"`
	BuildID  string   `json:"build_id"`
	Version  string   `json:"version"`
	PID      int      `json:"pid"`
	Epoch    string   `json:"epoch"`
	Head     string   `json:"head"`
	Instance Instance `json:"instance"`
}

// Instance describes what a serving process hosts.
type Instance struct {
	WorkingDir string `json:"working_dir"`
	// ChiefSessionIDs are the chief sessions this process holds.
	ChiefSessionIDs []string `json:"chief_session_ids,omitempty"`
}

// Scope names.
const (
	ScopeGlobal        = "global"
	ScopeProject       = "project"
	ScopeSessionPrefix = "session:"
)

// SessionScope returns the scope of one session's events.
func SessionScope(sessionID string) string { return ScopeSessionPrefix + sessionID }

// Stream control event types, sent by the server itself rather than
// recorded from a service.
const (
	EventSnapshot = "snapshot"
	EventResumed  = "resumed"
	EventResync   = "resync"
	EventHead     = "head"
)

// Headers and query parameters.
const (
	HeaderClient         = "X-Anvil-Client"
	HeaderIdempotencyKey = "Idempotency-Key"
	QueryClient          = "client"
	QueryScopes          = "scopes"
	QuerySince           = "since"
)

// PartAppend is the data of an append event: Text extends part Part of
// message MessageID, whose text the client must already hold exactly
// Offset bytes of. Otherwise the client refetches the message.
type PartAppend struct {
	MessageID string `json:"message_id"`
	Part      int    `json:"part"`
	Offset    int    `json:"offset"`
	Text      string `json:"text"`
}

// Endpoint is the run file a host writes next to its socket,
// <data dir>/run/<key>.json, so clients can find it. A <pid>.json run file
// has no Key: a listening window of an older build wrote it, not a host.
type Endpoint struct {
	PID             int      `json:"pid"`
	Socket          string   `json:"socket"`
	WorkingDir      string   `json:"working_dir"`
	ChiefSessionIDs []string `json:"chief_session_ids,omitempty"`
	BuildID         string   `json:"build_id"`
	Protocol        int      `json:"protocol"`

	// Host fields, set only by `anvil serve`.
	Key        string    `json:"key,omitempty"`
	Executable string    `json:"executable,omitempty"`
	StartToken int64     `json:"start_token,omitempty"`
	State      HostState `json:"state,omitempty"`
	// DirID is the working directory's identity (its inode), opaque
	// to clients, so a removed and recreated directory doesn't match.
	DirID string `json:"dir_id,omitempty"`
	// SessionIDs are the sessions with live state in the host now.
	SessionIDs []string `json:"session_ids,omitempty"`
	// EnvDigest hashes the environment the host started with.
	EnvDigest string `json:"env_digest,omitempty"`
}

// HostState is where a host is in its life.
type HostState string

const (
	HostStarting   HostState = "starting"
	HostReady      HostState = "ready"
	HostRestarting HostState = "restarting"
	HostStopping   HostState = "stopping"
)
