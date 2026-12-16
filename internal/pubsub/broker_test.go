package pubsub

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestPublish_DoesNotSetMustDeliver verifies the lossy path leaves the
// flag unset so forwarders keep using the lossy path downstream.
func TestPublish_DoesNotSetMustDeliver(t *testing.T) {
	t.Parallel()

	b := NewBroker[string]()
	defer b.Shutdown()

	ch := b.Subscribe(t.Context())
	b.Publish(UpdatedEvent, "delta")

	select {
	case ev := <-ch:
		require.False(t, ev.MustDeliver, "lossy Publish must not set MustDeliver")
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event")
	}
}

// TestPublishMustDeliver_SetsMustDeliver verifies terminal events carry
// the flag so fan-in forwarders can preserve delivery semantics.
func TestPublishMustDeliver_SetsMustDeliver(t *testing.T) {
	t.Parallel()

	b := NewBroker[string]()
	defer b.Shutdown()

	ch := b.Subscribe(t.Context())
	b.PublishMustDeliver(t.Context(), UpdatedEvent, "finish")

	select {
	case ev := <-ch:
		require.True(t, ev.MustDeliver, "PublishMustDeliver must set MustDeliver")
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event")
	}
}

// TestTap_SeesEveryEventInOrderEvenWhenSubscribersDrop verifies the tap
// gets every published event, in publish order and with its delivery
// flag, even when a full subscriber channel makes Publish drop it.
func TestTap_SeesEveryEventInOrderEvenWhenSubscribersDrop(t *testing.T) {
	t.Parallel()

	b := NewBrokerWithOptions[int](1)
	defer b.Shutdown()
	_ = b.Subscribe(t.Context())

	var got []Event[int]
	b.Tap(func(ev Event[int]) { got = append(got, ev) })
	for i := range 5 {
		b.Publish(UpdatedEvent, i)
	}
	b.PublishMustDeliver(t.Context(), UpdatedEvent, 5)

	require.Len(t, got, 6)
	for i, ev := range got {
		require.Equal(t, i, ev.Payload)
	}
	require.False(t, got[4].MustDeliver)
	require.True(t, got[5].MustDeliver)
	require.Positive(t, b.DropCount())

	b.Tap(nil)
	b.Publish(UpdatedEvent, 6)
	require.Len(t, got, 6, "a removed tap must not be called")
}
