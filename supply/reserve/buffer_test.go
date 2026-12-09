package reserve

import (
	"testing"
	"time"
)

// The buffer is capped per class and activation, time-boxed by its expiry
// with a rest after, and ends without a rest when normal capacity returns.
func TestBufferState(t *testing.T) {
	buf := Buffer{Expiry: time.Hour, Rest: time.Hour}
	def := BufferClass{Name: "default", Floor: 0.45, Requests: 2, Tokens: 1000}
	svc := BufferClass{Name: "service", Floor: 0.4, Requests: 5, Tokens: 1000}
	none := BufferClass{Name: "priority", Floor: 0.35, Requests: 0, Tokens: 1000}
	var nilState *BufferState
	if !nilState.Allow(def, buf, t0) || nilState.Allow(none, buf, t0) || nilState.Active(buf, t0) {
		t.Fatal("an account that never borrowed")
	}
	var b BufferState
	now := t0
	if b.Allow(none, buf, now) {
		t.Fatal("a class with no requests allows none")
	}
	for range 2 {
		if !b.Allow(def, buf, now) {
			t.Fatal("under the default cap")
		}
		b.Serve(def.Name, buf, now)
	}
	if b.Allow(def, buf, now) || !b.Allow(svc, buf, now) || !b.Active(buf, now) {
		t.Fatal("caps are per class")
	}
	b.Serve(svc.Name, buf, now)
	b.AddTokens(svc.Name, 1000)
	b.AddTokens("unserved", 1000)
	if b.Allow(svc, buf, now) || b.Tokens["unserved"] != 0 {
		t.Fatal("token cap, counted only for a class that served")
	}
	now = now.Add(buf.Expiry)
	if b.Active(buf, now) || b.Allow(svc, buf, now) {
		t.Fatal("expired: rests")
	}
	if !b.RestUntil.Equal(now.Add(buf.Rest)) {
		t.Fatalf("the rest runs from when the expiry was seen: %v", b.RestUntil)
	}
	if now = now.Add(buf.Rest); !b.Allow(def, buf, now) {
		t.Fatal("after the rest a new activation may start")
	}
	b.Serve(def.Name, buf, now)
	if b.Requests[def.Name] != 1 || b.Requests[svc.Name] != 0 {
		t.Fatalf("a fresh activation's caps: %+v", b)
	}
	b.End()
	if b.Active(buf, now) || !b.Allow(def, buf, now.Add(time.Minute)) {
		t.Fatal("ended by normal capacity: no rest")
	}
}

func TestEvaluateSettlesTheBuffer(t *testing.T) {
	p := policy()
	in := account(0.52, 4*day, 0.3)
	in.Starved = true
	in.Buffer = &BufferState{}
	for range 2 {
		if v := Evaluate(p, in, t0); v.Borrow != BorrowBuffer {
			t.Fatalf("under the default cap: %+v", v)
		}
		in.Buffer.Serve(in.Class, p.Buffer, t0)
	}
	if v := Evaluate(p, in, t0); v.Borrow != BorrowNone || v.Hold != HoldReserve {
		t.Fatalf("at the default cap: %+v", v)
	}
	later := t0.Add(p.Buffer.Expiry)
	if v := Evaluate(p, in, later); v.Borrow != BorrowNone || !in.Buffer.RestUntil.Equal(later.Add(p.Buffer.Rest)) {
		t.Fatalf("expired: %+v %+v", v, in.Buffer)
	}
	if v := Evaluate(p, in, later.Add(p.Buffer.Rest)); v.Borrow != BorrowBuffer {
		t.Fatalf("after the rest: %+v", v)
	}
	in.Class = "unknown"
	if v := Evaluate(p, in, later.Add(p.Buffer.Rest)); v.Borrow != BorrowNone {
		t.Fatalf("a class the policy does not name: %+v", v)
	}
}
