package message

// NoticeSourceKind says which section of a notice a source's entry is in.
type NoticeSourceKind string

const (
	// NoticeSourceResult is a background subagent call's result.
	NoticeSourceResult NoticeSourceKind = "result"
	// NoticeSourceJob is a background shell job's update.
	NoticeSourceJob NoticeSourceKind = "job"
)

// NoticeSource is one background job a job_event message reports on.
type NoticeSource struct {
	// ID is the task call's ID or the shell job's ID.
	ID string `json:"id"`
	// Start is the tool message holding the result of the call that
	// started the job, or "" when it wasn't recorded.
	Start string           `json:"start,omitempty"`
	Kind  NoticeSourceKind `json:"kind"`
	// Text is the source's entry in the notice, so another branch can be
	// given the same entry after the job's event is gone.
	Text string `json:"text"`
}

// NoticeSourcesContent records what a job_event message reports, next to
// the text the model sees. It isn't sent to the model.
type NoticeSourcesContent struct {
	Sources []NoticeSource `json:"sources"`
	// Carried marks a notice written when its results reached another
	// branch, or arrived while the user was on one.
	Carried bool `json:"carried,omitempty"`
}

func (NoticeSourcesContent) isPart() {}

// NoticeSources returns the sources the message records, if any.
func (m *Message) NoticeSources() (NoticeSourcesContent, bool) {
	for _, part := range m.Parts {
		if sources, ok := part.(NoticeSourcesContent); ok {
			return sources, true
		}
	}
	return NoticeSourcesContent{}, false
}
