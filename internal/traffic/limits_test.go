package traffic

import (
	"strings"
	"testing"
)

func TestReserveSubmit(t *testing.T) {
	l := Limits{Daily: 10, Second: 20, CancelBP: 10000}
	c := Counts{Orders: 5, Cancels: 2, Second: 19}
	if !l.CanReserveSubmit(c, 1) || l.CanReserveSubmit(c, 2) {
		t.Fatal("daily budget must include a cancel for each open order")
	}
	l.Daily, l.CancelBP = 100, 6666
	if l.CanReserveSubmit(c, 1) {
		t.Fatal("4/6 exceeds 66.66%")
	}
	l.CancelBP++
	if !l.CanReserveSubmit(c, 1) || l.CanReserveSubmit(c, -1) {
		t.Fatal("ratio boundary or invalid outstanding count")
	}
	c.Second++
	if l.CanReserveSubmit(c, 0) {
		t.Fatal("rolling second exhausted")
	}
}

func TestReserveSingleMatchesSerialBudget(t *testing.T) {
	for _, bp := range []int64{1, 5000, 8000, 10000} {
		l := Limits{Daily: 20, Second: 5, CancelBP: bp}
		for orders := int64(0); orders <= 21; orders++ {
			for cancels := int64(0); cancels <= 21; cancels++ {
				for second := int64(0); second <= 6; second++ {
					c := Counts{Orders: orders, Cancels: cancels, Second: second}
					want := orders+cancels+2 <= l.Daily && (cancels+1)*10000 <= (orders+1)*bp && second < l.Second
					if l.CanReserveSubmit(c, 0) != want {
						t.Fatalf("serial contract changed for %+v %+v", l, c)
					}
				}
			}
		}
	}
}

func TestRemainingMatchesCurrentCancelLimit(t *testing.T) {
	l := Limits{Daily: 100, Second: 20, CancelBP: 8000}
	for _, test := range []struct {
		c    Counts
		want Remaining
	}{
		{Counts{1, 0, 1}, Remaining{99, 19, 0, 0}},
		{Counts{2, 0, 0}, Remaining{98, 20, 1, 1}},
		{Counts{50, 2, 19}, Remaining{48, 1, 38, 1}},
		{Counts{75, 24, 0}, Remaining{1, 20, 36, 1}},
		{Counts{10, 13, 22}, Remaining{77, 0, 0, 0}},
		{Counts{80, 25, 0}, Remaining{0, 20, 39, 0}},
	} {
		got := l.Remaining(test.c)
		if got != test.want {
			t.Errorf("%v: got %v, want %v", test.c, got, test.want)
		}
		_, err := l.Check(test.c, true, true, 1)
		if (err == nil) != (got.CancelNow > 0) {
			t.Errorf("pause must not change cancel headroom: %v, %v", got, err)
		}
	}
}

func TestLimits(t *testing.T) {
	l := Limits{Daily: 30, Second: 20, CancelBP: 5000}
	for _, tc := range []struct {
		name                    string
		c                       Counts
		cancel, paused, blocked bool
		want                    string
	}{
		{"day equality", Counts{Orders: 25, Cancels: 4}, false, false, false, "单日申报达到"},
		{"day exceeded by cancel", Counts{Orders: 25, Cancels: 5}, true, false, true, "单日申报超限"},
		{"rate equality", Counts{Orders: 19, Second: 19}, false, false, false, "达到 20 笔/s"},
		{"rate exceeded", Counts{Orders: 20, Second: 20}, true, false, true, "第 21 笔"},
		{"ratio equality", Counts{Orders: 4, Cancels: 1}, true, true, false, "达到 50.00%"},
		{"ratio exceeded", Counts{Orders: 4, Cancels: 2}, true, false, true, "3/4"},
		{"ratio does not block submission", Counts{Orders: 4, Cancels: 3}, false, false, false, ""},
		{"no denominator", Counts{}, true, false, true, "无当日"},
		{"pause", Counts{}, false, true, true, "暂停"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := l.Check(tc.c, tc.cancel, tc.paused, 1)
			if (err != nil) != tc.blocked {
				t.Fatal(msg, err)
			}
			if err != nil {
				msg = err.Error()
			}
			if !strings.Contains(msg, tc.want) || (tc.want == "" && msg != "") {
				t.Fatal(msg)
			}
		})
	}
	if _, err := (Limits{30, 20, 3333}).Check(Counts{Orders: 3}, true, false, 1); err == nil {
		t.Fatal("rounded 1/3 down to 33.33%")
	}
	for _, bad := range []Limits{{0, 20, 5000}, {100, 0, 5000}, {100, 20, 0}, {100, 20, 10001}} {
		if bad.Valid() {
			t.Fatal(bad)
		}
	}
}
