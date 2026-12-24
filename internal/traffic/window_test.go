package traffic

import (
	"testing"
	"time"
)

func TestPublicationWindow(t *testing.T) {
	s := Scope{Environment: "test", Account: "fixture", Day: "2026-12-24", CounterTradeDate: true}
	at := time.Unix(1000, 0)
	w := &Window{scope: s, at: at}
	l := Limits{Second: 20, Daily: 1000, CancelBP: 10000}
	for i := range 20 {
		w = w.PublishedSubmit(s, at.Add(time.Duration(i)*time.Millisecond))
	}
	now := at.Add(time.Second - time.Microsecond)
	if c := w.At(s, now); c.Second != 20 || c.Orders != 20 {
		t.Fatal(c)
	} else if _, e := l.Check(*c, true, false, 1); e == nil {
		t.Fatal("shared cancel limit bypassed")
	}
	next := w.PublishedSubmit(s, at.Add(time.Second))
	if c := next.At(s, at.Add(time.Second)); c.Second != 20 || c.Orders != 21 {
		t.Fatal(c)
	}
	if w.At(s, now).Second != 20 || next.At(s, at) != nil || next.At(s, at.Add(2*time.Second)).Second != 0 {
		t.Fatal("window mutation or clock regression")
	}
	s.Day = "2026-12-25"
	if w.At(s, now) != nil {
		t.Fatal("cross-day reuse")
	}
}
