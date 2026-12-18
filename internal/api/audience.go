package api

import (
	"encoding/json"
	"errors"
)

// audienceAll is the wire form of an audience of every client.
const audienceAll = "all"

// Audience is the clients a prompt or notification is addressed to: on the
// wire an array of client IDs, or the string "all". The zero value is
// absent, for a process whose prompts never leave it.
type Audience struct {
	All       bool
	ClientIDs []string
}

// MarshalJSON writes "all" or the client IDs.
func (a Audience) MarshalJSON() ([]byte, error) {
	if a.All {
		return json.Marshal(audienceAll)
	}
	return json.Marshal(a.ClientIDs)
}

// UnmarshalJSON reads "all" or an array of client IDs.
func (a *Audience) UnmarshalJSON(data []byte) error {
	var s string
	if json.Unmarshal(data, &s) == nil {
		if s != audienceAll {
			return errors.New(`audience must be "all" or an array of client IDs`)
		}
		*a = Audience{All: true}
		return nil
	}
	var ids []string
	if err := json.Unmarshal(data, &ids); err != nil {
		return err
	}
	*a = Audience{ClientIDs: ids}
	return nil
}
