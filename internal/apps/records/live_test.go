package records

import (
	"context"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/waittest"
)

// liveRig is a rig with a hub on its file. A tick of an hour leaves Poke as the only read.
type liveRig struct {
	rig
	h *Hub
}

func (r liveRig) subscribe(after int64, types ...string) *Sub {
	r.t.Helper()
	s, err := r.h.Subscribe(context.Background(), r.at, after, types, false)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(s.Close)
	return s
}

func (r liveRig) frame(s *Sub) core.LiveFrame {
	r.t.Helper()
	select {
	case f := <-s.Frames():
		return f
	case <-time.After(waittest.D(waittest.Default)):
		r.t.Fatal("no frame")
		return core.LiveFrame{}
	}
}

// change reads one frame, and checks the change of id.
func (r liveRig) change(s *Sub, seq int64, typ, id, action string) {
	r.t.Helper()
	want := core.LiveFrame{V: core.Protocol, Type: core.LiveChange, Seq: seq, Record: typ, ID: id, Action: action, Revision: 1}
	if got := r.frame(s); got != want {
		r.t.Fatalf("frame %+v, want %+v", got, want)
	}
}

func TestHubOtherWriter(t *testing.T) {
	r := newLiveRig(t, 10*time.Millisecond)
	s := r.subscribe(-1)
	r.frame(s)
	other := r.rig
	pool := NewPool() // the handle of a service
	t.Cleanup(pool.CloseAll)
	other.s = NewStore(pool)
	other.add("car", "civic", `{"name":"Civic"}`)
	r.change(s, 1, "car", "civic", core.RecordActionAdded)
}

func TestHubReplayAfter(t *testing.T) {
	r := newLiveRig(t, time.Hour)
	r.add("car", "a", `{"name":"A"}`)
	r.add("car", "b", `{"name":"B"}`)
	first := r.subscribe(-1)
	if f := r.frame(first); f.Seq != 2 {
		t.Fatalf("hello %+v", f)
	}
	r.add("car", "c", `{"name":"C"}`) // no Poke: the next socket reads the feed
	s := r.subscribe(1)
	if f := r.frame(s); f.Type != core.LiveHello || f.Seq != 3 {
		t.Fatalf("hello %+v", f)
	}
	r.change(s, 2, "car", "b", core.RecordActionAdded)
	r.change(s, 3, "car", "c", core.RecordActionAdded)
	r.change(first, 3, "car", "c", core.RecordActionAdded)
}

func TestHubResync(t *testing.T) {
	r := newLiveRig(t, time.Hour)
	db, err := r.s.pool.Open(context.Background(), r.at.Path)
	if err != nil {
		t.Fatal(err)
	}
	r.add("car", "a", `{"name":"A"}`)
	r.add("car", "b", `{"name":"B"}`)
	if _, err := db.Exec(`UPDATE _trebi_changes SET at='2000-01-01T00:00:00.000Z' WHERE seq=1`); err != nil {
		t.Fatal(err)
	}
	r.h.maintain(context.Background()) // the old change goes
	for name, c := range map[string]struct {
		after int64
		want  string
	}{"gone": {0, core.LiveResync}, "kept": {1, core.LiveChange}, "of another file": {9, core.LiveResync}} {
		s := r.subscribe(c.after)
		r.frame(s)
		if f := r.frame(s); f.Type != c.want || f.Seq != 2 {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func newLiveRig(t *testing.T, tick time.Duration) liveRig {
	t.Helper()
	r := liveRig{rig: newRig(t)}
	r.h = NewHub(r.s.pool)
	r.h.Tick = tick
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.h.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}
