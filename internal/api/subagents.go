package api

// StoredSubagentCall is a task call's stored link, as subagent_call.get
// returns it. Times are Unix ms; FinishedAt and NotifiedAt are 0 until
// then.
type StoredSubagentCall struct {
	ID         string  `json:"id"`
	SessionID  string  `json:"session_id"`
	Kind       string  `json:"kind"`
	Cost       float64 `json:"cost"`
	CreatedAt  int64   `json:"created_at"`
	FinishedAt int64   `json:"finished_at,omitempty"`
	Background bool    `json:"background,omitempty"`
	State      string  `json:"state,omitempty"`
	// InstanceID, PID and InstanceStartToken name the process running a
	// background call.
	InstanceID         string `json:"instance_id,omitempty"`
	PID                int    `json:"pid,omitempty"`
	InstanceStartToken int64  `json:"instance_start_token,omitempty"`
	Result             string `json:"result,omitempty"`
	NotifiedAt         int64  `json:"notified_at,omitempty"`
}
