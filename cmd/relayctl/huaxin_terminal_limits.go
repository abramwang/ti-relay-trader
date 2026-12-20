package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// Both the unique order and each distinct cancel request consume one slot.
// Counts come from confirmed Relay publications, not queued UI clicks, fills,
// or the number of times a report was received.
type hxCounts struct {
	Orders  int64 `json:"orders"`
	Cancels int64 `json:"cancels"`
	Second  int64 `json:"second"`
}

type hxLimits struct {
	Daily    int64 `json:"daily"`
	Second   int64 `json:"second"`
	CancelBP int64 `json:"cancel_bp"`
}

func (l hxLimits) valid() bool {
	return l.Daily >= 1 && l.Daily <= 1000000 && l.Second >= 1 && l.Second <= 1000 && l.CancelBP >= 1 && l.CancelBP <= 10000
}

func (l hxLimits) check(c hxCounts, cancel, paused bool) (string, error) {
	if !l.valid() {
		return "", errors.New("阈值设置无效，未发送")
	}
	if paused && !cancel {
		return "", errors.New("新报单已暂停，未发送")
	}
	var warnings []string
	daily := c.Orders + c.Cancels
	if daily+1 > l.Daily {
		return "", fmt.Errorf("单日申报超限：已发 %d，本次将达 %d，限额 %d 笔", daily, daily+1, l.Daily)
	}
	if c.Second+1 > l.Second {
		return "", fmt.Errorf("瞬时申报速率超限：滚动 1 秒内已发 %d，本次第 %d 笔，限额 %d 笔/s", c.Second, c.Second+1, l.Second)
	}
	if daily+1 == l.Daily {
		warnings = append(warnings, fmt.Sprintf("单日申报达到 %d 笔", l.Daily))
	}
	if c.Second+1 == l.Second {
		warnings = append(warnings, fmt.Sprintf("瞬时申报达到 %d 笔/s", l.Second))
	}
	if cancel {
		if c.Orders == 0 {
			return "", errors.New("无当日新报单记录，无法核实撤单比例")
		}
		projected, allowed := (c.Cancels+1)*10000, c.Orders*l.CancelBP
		if projected > allowed {
			return "", fmt.Errorf("全日撤单比例超限：本次将达 %d/%d，阈值 %.2f%%", c.Cancels+1, c.Orders, float64(l.CancelBP)/100)
		}
		if projected == allowed {
			warnings = append(warnings, fmt.Sprintf("全日撤单比例达到 %.2f%%", float64(l.CancelBP)/100))
		}
	}
	return strings.Join(warnings, "；"), nil
}

// Take this snapshot under the account publisher lock for dispatch. Include
// the legacy trial and count batch children, never just the displayed page.
func hxFlow(ctx context.Context, db trialLedgerReader, account, day string) (hxCounts, error) {
	var c hxCounts
	var uncertain bool
	err := db.QueryRowContext(ctx, `WITH t AS (SELECT statement_timestamp() AS now),
	flow AS (
		SELECT i.action,p.published_at,t.now,
		CASE WHEN i.action='order.batch.submit' THEN jsonb_array_length(i.body_text::jsonb#>'{payload,orders}') ELSE 1 END AS n
		FROM securities_command_intents i CROSS JOIN t
		LEFT JOIN securities_command_publications p USING(command_id,account_id)
		WHERE i.environment='test' AND i.account_id=$1 AND
		(COALESCE(p.published_at,i.registered_at) AT TIME ZONE 'Asia/Shanghai')::date=$2::date
	)
	SELECT COALESCE(sum(n) FILTER(WHERE action <> 'order.cancel'),0),
		count(*) FILTER(WHERE action='order.cancel'),
		COALESCE(sum(n) FILTER(WHERE published_at>now-interval '1 second'),0),
		COALESCE(bool_or(published_at IS NULL OR published_at>now OR n IS NULL OR n<1),false)
	FROM flow`, account, day).Scan(&c.Orders, &c.Cancels, &c.Second, &uncertain)
	if err != nil || uncertain {
		return hxCounts{}, errors.New("当日申报统计或发布结果待核对，未发送新指令")
	}
	return c, nil
}

type hxTicket struct {
	Security string `json:"security"`
	Side     string `json:"side"`
	Method   string `json:"method"`
	Price    string `json:"price"`
	Qty      string `json:"qty"`
}

func (o hxTicket) validate(tickFor func(string) (string, error)) (float64, int64, error) {
	if !hxMainBoard.MatchString(o.Security) {
		return 0, 0, errors.New("证券代码错误：需六位代码及 .SH 或 .SZ 市场")
	}
	if o.Method != "limit" {
		return 0, 0, errors.New("委托方式错误：仅支持限价委托")
	}
	if o.Side != "B" && o.Side != "S" {
		return 0, 0, errors.New("买卖方向错误")
	}
	q, err := strconv.ParseInt(o.Qty, 10, 64)
	// This test ticket is for ordinary SH/SZ A-share main-board round lots.
	// Do not apply this restriction to ETF, STAR, bond or odd-lot disposal.
	if err != nil || strconv.FormatInt(q, 10) != o.Qty || q <= 0 || q%100 != 0 || q > 1000000 {
		return 0, 0, errors.New("委托数量错误：测评整手单须为 100 股的正整数倍，最多 100 万股")
	}
	if !trialDecimal.MatchString(o.Price) {
		return 0, 0, errors.New("委托价格错误：请输入正数限价")
	}
	price, _ := new(big.Rat).SetString(o.Price)
	if price.Sign() <= 0 {
		return 0, 0, errors.New("委托价格必须大于零")
	}
	tick, err := tickFor(o.Security)
	if err != nil {
		return 0, 0, err
	}
	if !trialDecimal.MatchString(tick) {
		return 0, 0, errors.New("未取得证券最小变动价位")
	}
	step, _ := new(big.Rat).SetString(tick)
	if step.Sign() <= 0 {
		return 0, 0, errors.New("最小变动价位不可用")
	}
	if !new(big.Rat).Quo(price, step).IsInt() {
		return 0, 0, fmt.Errorf("委托价格 %s 不符合最小变动价位 %s", o.Price, tick)
	}
	v, _ := price.Float64()
	// Check the exact decimal text that will go through the float wire.
	wire, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'f', -1, 64))
	if wire.Cmp(price) != 0 {
		return 0, 0, errors.New("价格无法无损传递")
	}
	return v, q, nil
}
