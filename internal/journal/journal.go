// Package journal orders every change an Anvil instance publishes. Each
// entry gets the next sequence number when it is appended, entries are
// kept in a ring bounded by bytes, and readers resume from any sequence
// number the ring still holds.
package journal

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// Entry is one recorded change. Append is set, and Data empty, for
// [api.ClassAppend] entries.
type Entry struct {
	Seq    uint64
	Type   string
	Class  api.Class
	Scope  string
	Key    string
	Data   json.RawMessage
	Append *api.PartAppend
}

func (e Entry) size() int {
	n := len(e.Type) + len(e.Scope) + len(e.Key) + len(e.Data) + 64
	if e.Append != nil {
		n += len(e.Append.MessageID) + len(e.Append.Text)
	}
	return n
}

// Journal is safe for concurrent use.
type Journal struct {
	mu       sync.Mutex
	epoch    string
	head     uint64
	ring     []Entry
	bytes    int
	maxBytes int
	changed  chan struct{}
}

// New returns a journal that keeps at most maxBytes of entries, with a
// fresh random epoch.
func New(maxBytes int) *Journal {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return &Journal{
		epoch:    hex.EncodeToString(b[:]),
		maxBytes: maxBytes,
		changed:  make(chan struct{}),
	}
}

// Epoch identifies this journal; cursors from another epoch are foreign.
func (j *Journal) Epoch() string { return j.epoch }

// Append stamps e with the next sequence number, records it and returns
// the number.
func (j *Journal) Append(e Entry) uint64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.head++
	e.Seq = j.head
	j.ring = append(j.ring, e)
	j.bytes += e.size()
	if j.bytes > j.maxBytes {
		// Evict down to 90% of the budget at once, so a full ring copies
		// itself once per batch rather than on every append.
		target := j.maxBytes / 10 * 9
		evict := 0
		for j.bytes > target && evict < len(j.ring)-1 {
			j.bytes -= j.ring[evict].size()
			evict++
		}
		j.ring = append(j.ring[:0:0], j.ring[evict:]...)
	}
	close(j.changed)
	j.changed = make(chan struct{})
	return e.Seq
}

// Head returns the sequence number of the newest entry, or 0.
func (j *Journal) Head() uint64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.head
}

// Changed returns a channel closed by the next Append.
func (j *Journal) Changed() <-chan struct{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.changed
}

// Since returns up to max entries after seq after, oldest first. ok is
// false when entries after it were already evicted, or when after is
// newer than the head, so the reader must resync.
func (j *Journal) Since(after uint64, max int) (entries []Entry, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if after > j.head {
		return nil, false
	}
	if len(j.ring) == 0 {
		return nil, after == j.head
	}
	oldest := j.ring[0].Seq
	if after+1 < oldest {
		return nil, false
	}
	start := int(after + 1 - oldest)
	end := min(len(j.ring), start+max)
	return append([]Entry(nil), j.ring[start:end]...), true
}

// Cursor encodes seq as an opaque cursor for clients.
func (j *Journal) Cursor(seq uint64) string {
	return j.epoch + "." + strconv.FormatUint(seq, 10)
}

// ParseCursor decodes a cursor from Cursor. ok is false for malformed
// cursors and ones from another epoch.
func (j *Journal) ParseCursor(cursor string) (seq uint64, ok bool) {
	epoch, num, found := strings.Cut(cursor, ".")
	if !found || epoch != j.epoch {
		return 0, false
	}
	seq, err := strconv.ParseUint(num, 10, 64)
	if err != nil {
		return 0, false
	}
	return seq, true
}

// Coalesce shrinks a window of entries for a reader that has fallen
// behind. A state entry supersedes earlier state and append entries with
// its key; an append extends the previous append of the same key when it
// starts where that one ended and no other entry for the key came
// between. Ordered entries are never dropped. Survivors keep strictly
// increasing sequence numbers.
func Coalesce(entries []Entry) []Entry {
	kept := make([]bool, len(entries))
	out := make([]Entry, len(entries))
	copy(out, entries)
	lastState := map[string]int{}
	lastAppend := map[string]int{}
	appendsByKey := map[string][]int{}
	for i, e := range out {
		kept[i] = true
		if e.Key == "" {
			continue
		}
		switch e.Class {
		case api.ClassState:
			if prev, ok := lastState[e.Key]; ok {
				kept[prev] = false
			}
			for _, a := range appendsByKey[e.Key] {
				kept[a] = false
			}
			appendsByKey[e.Key] = nil
			lastState[e.Key] = i
			delete(lastAppend, e.Key)
		case api.ClassAppend:
			prev, ok := lastAppend[e.Key]
			if ok && kept[prev] && contiguous(out[prev].Append, e.Append) {
				merged := *out[prev].Append
				merged.Text += e.Append.Text
				out[i].Append = &merged
				kept[prev] = false
			}
			lastAppend[e.Key] = i
			appendsByKey[e.Key] = append(appendsByKey[e.Key], i)
		default:
			delete(lastAppend, e.Key)
		}
	}
	result := make([]Entry, 0, len(out))
	for i, e := range out {
		if kept[i] {
			result = append(result, e)
		}
	}
	return result
}

func contiguous(prev, next *api.PartAppend) bool {
	return prev != nil && next != nil &&
		prev.MessageID == next.MessageID && prev.Part == next.Part &&
		prev.Offset+len(prev.Text) == next.Offset
}
