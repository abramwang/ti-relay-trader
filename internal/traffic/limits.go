// Package traffic enforces per-account limits at Relay command publication.
package traffic

import (
	"errors"
	"fmt"
	"strings"
)

// Both the unique order and each distinct cancel request consume one slot.
// Counts come from confirmed Relay publications, not queued UI clicks, fills,
// or the number of times a report was received.
type Counts struct {
	Orders  int64 `json:"orders"`
	Cancels int64 `json:"cancels"`
	Second  int64 `json:"second"`
}

type Limits struct {
	Daily    int64 `json:"daily"`
	Second   int64 `json:"second"`
	CancelBP int64 `json:"cancel_bp"`
}

func (l Limits) Valid() bool {
	return l.Daily >= 1 && l.Daily <= 1000000 && l.Second >= 1 && l.Second <= 1000 && l.CancelBP >= 1 && l.CancelBP <= 10000
}

// Remaining describes already published traffic, not an admission or a
// reservation. Never count future orders in the cancellation denominator.
type Remaining struct {
	Daily       int64 `json:"daily"`
	Second      int64 `json:"second"`
	CancelRatio int64 `json:"cancel_ratio"`
	CancelNow   int64 `json:"cancel_now"`
}

func (l Limits) Remaining(c Counts) Remaining {
	daily := max(0, l.Daily-c.Orders-c.Cancels)
	second := max(0, l.Second-c.Second)
	ratio := max(0, c.Orders*l.CancelBP/10000-c.Cancels)
	return Remaining{Daily: daily, Second: second, CancelRatio: ratio, CancelNow: min(daily, second, ratio)}
}

// CanReserveSubmit protects one future cancellation per open order, including
// the proposed submit. Only the submit consumes the current rolling second.
func (l Limits) CanReserveSubmit(c Counts, open int64) bool {
	if !l.Valid() || open < 0 || open > c.Orders || c.Orders < 0 || c.Orders >= l.Daily ||
		c.Cancels < 0 || c.Cancels >= l.Daily || c.Second < 0 || c.Second >= l.Second {
		return false
	}
	c.Orders++
	left := l.Remaining(c)
	return left.Daily > open && left.CancelRatio > open
}

func (l Limits) Check(c Counts, cancel, paused bool, n int64) (string, error) {
	if !l.Valid() || n < 1 || n > 1000000 || (cancel && n != 1) {
		return "", errors.New("阈值设置无效，未发送")
	}
	if paused && !cancel {
		return "", errors.New("新报单已暂停，未发送")
	}
	var warnings []string
	daily := c.Orders + c.Cancels
	if daily+n > l.Daily {
		return "", fmt.Errorf("单日申报超限：已发 %d，本次将达 %d，限额 %d 笔", daily, daily+n, l.Daily)
	}
	if c.Second+n > l.Second {
		return "", fmt.Errorf("瞬时申报速率超限：滚动 1 秒内已发 %d，本次第 %d 笔，限额 %d 笔/s", c.Second, c.Second+n, l.Second)
	}
	if daily+n == l.Daily {
		warnings = append(warnings, fmt.Sprintf("单日申报达到 %d 笔", l.Daily))
	}
	if c.Second+n == l.Second {
		warnings = append(warnings, fmt.Sprintf("瞬时申报达到 %d 笔/s", l.Second))
	}
	if cancel {
		if c.Orders == 0 {
			return "", errors.New("无当日新报单记录，无法核实撤单比例")
		}
		projected, allowed := (c.Cancels+n)*10000, c.Orders*l.CancelBP
		if projected > allowed {
			return "", fmt.Errorf("全日撤单比例超限：本次将达 %d/%d，阈值 %.2f%%", c.Cancels+n, c.Orders, float64(l.CancelBP)/100)
		}
		if projected == allowed {
			warnings = append(warnings, fmt.Sprintf("全日撤单比例达到 %.2f%%", float64(l.CancelBP)/100))
		}
	}
	return strings.Join(warnings, "；"), nil
}
