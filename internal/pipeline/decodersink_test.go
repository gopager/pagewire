package pipeline

import (
	"testing"

	"github.com/gopager/pagewire/internal/decoder"
	"github.com/gopager/pagewire/internal/message"
)

// TestEventCountsReachMessageQuality checks that events carrying a count
// are added in full to the quality data of the next message.
func TestEventCountsReachMessageQuality(t *testing.T) {
	var got []*message.Message
	s := &DecoderSink{handler: func(m *message.Message) { got = append(got, m) }}
	e := &channelEvents{sink: s, protocol: "pocsag1200", channel: &Channel{Name: "ch"}}
	e.Event(decoder.Event{Kind: decoder.EventUncorrectable, Count: 3})
	e.Event(decoder.Event{Kind: decoder.EventBitsCorrected, Count: 5})
	e.Message(&message.Message{})
	e.Message(&message.Message{})
	if len(got) != 2 {
		t.Fatalf("got %d messages", len(got))
	}
	if q := got[0].Quality; q.Uncorrectable != 3 || q.BitsCorrected != 5 {
		t.Errorf("first message quality = %+v, want 3 uncorrectable and 5 bits corrected", q)
	}
	if q := got[1].Quality; q.Uncorrectable != 0 || q.BitsCorrected != 0 {
		t.Errorf("counts must reset after a message, got %+v", q)
	}
}
