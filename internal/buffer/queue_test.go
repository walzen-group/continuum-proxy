package buffer_test

import (
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/buffer"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestQueue_RestartOrder(t *testing.T) {
	root := t.TempDir()
	open := func() *buffer.Queue {
		q, e := buffer.Open(root, "m")
		if e != nil {
			t.Fatal(e)
		}
		return q
	}
	q := open()
	u := protocol.UsageEntry{IdempotencyKey: "b/1", MachineID: "m", SubscriptionID: "s", RecordedAt: time.Now()}
	m := protocol.MeterSnapshot{IdempotencyKey: "a", MachineID: "m", SubscriptionID: "s", CapturedAt: time.Now(), WindowKind: "week"}
	for _, p := range []protocol.Payload{u, m, u} {
		if err := q.Put(p); err != nil {
			t.Fatal(err)
		}
	}
	q = open()
	if err := q.Put(m); err != nil {
		t.Fatal(err)
	}
	if q.Ack("unknown") == nil {
		t.Fatal("foreign ack")
	}
	for _, want := range []protocol.Payload{u, m} {
		name, p, e := q.Head()
		if e != nil || p.FrameType() != want.FrameType() {
			t.Fatal(p, e)
		}
		if e = q.Ack(name); e != nil {
			t.Fatal(e)
		}
		q = open()
	}
	if _, p, e := q.Head(); e != nil || p != nil {
		t.Fatal(p, e)
	}
}
