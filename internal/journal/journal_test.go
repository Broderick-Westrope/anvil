package journal_test

import (
	"sync"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/journal"
	"github.com/stretchr/testify/require"
)

func TestAppend_ConcurrentSourcesKeepTheirOwnOrderWithNoGaps(t *testing.T) {
	t.Parallel()

	j := journal.New(1 << 30)
	const sources = 8
	const perSource = 500
	var wg sync.WaitGroup
	for s := range sources {
		wg.Go(func() {
			for i := range perSource {
				j.Append(journal.Entry{Type: "t", Scope: string(rune('a' + s)), Key: string(rune('0' + i%10))})
			}
		})
	}
	wg.Wait()

	entries, ok := j.Since(0, sources*perSource+1)
	require.True(t, ok)
	require.Len(t, entries, sources*perSource)
	for i, e := range entries {
		require.Equal(t, uint64(i+1), e.Seq)
	}
	require.Equal(t, uint64(sources*perSource), j.Head())
}

func TestSince_ReportsEvictionAndFutureCursorsAsResync(t *testing.T) {
	t.Parallel()

	j := journal.New(400)
	for range 20 {
		j.Append(journal.Entry{Type: "t", Data: []byte(`"0123456789012345678901234567890123456789"`)})
	}

	_, ok := j.Since(0, 100)
	require.False(t, ok, "evicted entries need a resync")
	_, ok = j.Since(j.Head()+1, 100)
	require.False(t, ok, "a cursor past the head is foreign")

	entries, ok := j.Since(j.Head()-1, 100)
	require.True(t, ok)
	require.Len(t, entries, 1)
	require.Equal(t, j.Head(), entries[0].Seq)

	entries, ok = j.Since(j.Head(), 100)
	require.True(t, ok)
	require.Empty(t, entries)
}

func TestSince_EmptyJournal(t *testing.T) {
	t.Parallel()

	j := journal.New(1024)
	entries, ok := j.Since(0, 10)
	require.True(t, ok)
	require.Empty(t, entries)
}

func TestCursor_RoundTripsAndRejectsForeignEpochs(t *testing.T) {
	t.Parallel()

	j := journal.New(1024)
	other := journal.New(1024)

	seq, ok := j.ParseCursor(j.Cursor(42))
	require.True(t, ok)
	require.Equal(t, uint64(42), seq)

	_, ok = j.ParseCursor(other.Cursor(42))
	require.False(t, ok)
	_, ok = j.ParseCursor("garbage")
	require.False(t, ok)
	_, ok = j.ParseCursor(j.Epoch() + ".x")
	require.False(t, ok)
}

func TestChanged_ClosesOnAppend(t *testing.T) {
	t.Parallel()

	j := journal.New(1024)
	ch := j.Changed()
	select {
	case <-ch:
		t.Fatal("closed before any append")
	default:
	}
	j.Append(journal.Entry{Type: "t"})
	<-ch
}

func appendEntry(seq uint64, key string, offset int, text string) journal.Entry {
	return journal.Entry{
		Seq: seq, Class: api.ClassAppend, Key: key,
		Append: &api.PartAppend{MessageID: key, Part: 0, Offset: offset, Text: text},
	}
}

func TestCoalesce(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in   []journal.Entry
		want []journal.Entry
	}{
		"contiguous appends merge into the later position": {
			in:   []journal.Entry{appendEntry(1, "m", 0, "ab"), appendEntry(2, "m", 2, "cd")},
			want: []journal.Entry{appendEntry(2, "m", 0, "abcd")},
		},
		"a gap in offsets keeps both appends": {
			in:   []journal.Entry{appendEntry(1, "m", 0, "ab"), appendEntry(2, "m", 5, "cd")},
			want: []journal.Entry{appendEntry(1, "m", 0, "ab"), appendEntry(2, "m", 5, "cd")},
		},
		"an ordered entry for the key stops merging": {
			in: []journal.Entry{
				appendEntry(1, "m", 0, "ab"),
				{Seq: 2, Class: api.ClassOrdered, Key: "m"},
				appendEntry(3, "m", 2, "cd"),
			},
			want: []journal.Entry{
				appendEntry(1, "m", 0, "ab"),
				{Seq: 2, Class: api.ClassOrdered, Key: "m"},
				appendEntry(3, "m", 2, "cd"),
			},
		},
		"a state entry supersedes earlier state and appends for its key": {
			in: []journal.Entry{
				{Seq: 1, Class: api.ClassState, Key: "m", Data: []byte(`1`)},
				appendEntry(2, "m", 0, "ab"),
				{Seq: 3, Class: api.ClassState, Key: "other"},
				{Seq: 4, Class: api.ClassState, Key: "m", Data: []byte(`2`)},
			},
			want: []journal.Entry{
				{Seq: 3, Class: api.ClassState, Key: "other"},
				{Seq: 4, Class: api.ClassState, Key: "m", Data: []byte(`2`)},
			},
		},
		"ordered entries are never dropped": {
			in: []journal.Entry{
				{Seq: 1, Class: api.ClassOrdered, Key: "m"},
				{Seq: 2, Class: api.ClassState, Key: "m"},
			},
			want: []journal.Entry{
				{Seq: 1, Class: api.ClassOrdered, Key: "m"},
				{Seq: 2, Class: api.ClassState, Key: "m"},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, journal.Coalesce(tc.in))
		})
	}
}
