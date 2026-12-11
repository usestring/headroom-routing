package place

import (
	"crypto/sha256"
	"encoding/binary"
	"testing"
	"time"
)

func TestPartitionHashLayout(t *testing.T) {
	p := testPlacer(1, Params{HashSeed: []byte("seed")})
	// A partition sits between scope and id with its own zero byte, so a
	// caller whose session key has more parts can join them with zero bytes.
	h := sha256.Sum256([]byte("seed" + "t\x00" + "pol\x00prov\x00" + "s\x00" + "x\x00"))
	if got := p.keyHash(sessionKey{"t", "pol\x00prov", "s"}, "x"); got != binary.BigEndian.Uint64(h[:8]) {
		t.Fatal("partitioned hash input is not seed, scope, partition, id, account")
	}
	h = sha256.Sum256([]byte("seed" + "t\x00" + "s\x00" + "x\x00"))
	if got := p.keyHash(sessionKey{"t", "", "s"}, "x"); got != binary.BigEndian.Uint64(h[:8]) {
		t.Fatal("an empty partition changed the hash")
	}
}

func TestPartitionSeparatesSessions(t *testing.T) {
	p := testPlacer(1, Params{ScopeSessions: 2, Sessions: 8})
	a := []Candidate{acct("a", 0, 0.1, 0.1, t0)}
	b := []Candidate{acct("b", 0, 0.1, 0.1, t0)}
	p.Route(t0, Request{Scope: "t", Partition: "p", Session: "s"}, a)
	p.Route(t0, Request{Scope: "t", Partition: "q", Session: "s"}, b)
	if x, _ := p.Lookup("t", "p", "s"); x.Account != "a" || x.Partition != "p" {
		t.Fatalf("partition p: %+v", x)
	}
	if x, _ := p.Lookup("t", "q", "s"); x.Account != "b" {
		t.Fatalf("partition q: %+v", x)
	}
	if _, ok := p.Lookup("t", "", "s"); ok {
		t.Fatal("the unpartitioned session exists")
	}
	// The scope's share counts both partitions: a third session is untracked.
	if d := p.Route(t0, Request{Scope: "t", Partition: "r", Session: "s"}, a); d.Rule != RuleUntracked {
		t.Fatalf("the scope share is per partition: %+v", d)
	}
}

func TestSettleAcrossPartitions(t *testing.T) {
	p := testPlacer(1, Params{})
	a := []Candidate{acct("a", 0, 0.1, 0.1, t0)}
	p.Route(t0, Request{Scope: "t", Partition: "p", Session: "s"}, a)
	p.Route(t0, Request{Scope: "t", Partition: "q", Session: "s"}, a)
	now := t0.Add(time.Minute)
	b := []Candidate{acct("b", 0, 0.1, 0.1, now)}
	p.Route(now, Request{Scope: "t", Partition: "p", Session: "s"}, b)
	p.Route(now, Request{Scope: "t", Partition: "q", Session: "s"}, b)
	// A result names the id and account only: it settles the later move.
	p.Settle(now, "s", "b", false)
	if x, _ := p.Lookup("t", "q", "s"); x.Account != "a" || x.Previous != "" {
		t.Fatalf("the later move did not settle: %+v", x)
	}
	if x, _ := p.Lookup("t", "p", "s"); x.Account != "b" || x.Previous != "a" {
		t.Fatalf("the earlier move settled: %+v", x)
	}
	p.Settle(now, "s", "b", false)
	if x, _ := p.Lookup("t", "p", "s"); x.Previous != "a" {
		t.Fatalf("a second result found the overwritten move: %+v", x)
	}
}

func TestPartitionRoundTrip(t *testing.T) {
	p := testPlacer(1, Params{})
	a := []Candidate{acct("a", 0, 0.1, 0.1, t0)}
	b := []Candidate{acct("b", 0, 0.1, 0.1, t0)}
	p.Route(t0, Request{Scope: "t", Partition: "p", Session: "s"}, a)
	p.Route(t0, Request{Scope: "t", Partition: "q", Session: "s"}, b)
	q := testPlacer(2, Params{})
	if n := q.Restore(p.Bindings(), t0); n != 2 {
		t.Fatalf("restored %d", n)
	}
	if x, _ := q.Lookup("t", "q", "s"); x.Account != "b" {
		t.Fatalf("restored q: %+v", x)
	}
	r := testPlacer(3, Params{})
	for _, x := range p.Bindings() {
		if !r.Adopt(x, t0) {
			t.Fatalf("adopt %+v", x)
		}
	}
	if x, _ := r.Lookup("t", "p", "s"); x.Account != "a" {
		t.Fatalf("adopted p: %+v", x)
	}
}
