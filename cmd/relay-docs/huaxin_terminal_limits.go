package main

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"ti-relay-trader/internal/traffic"
)

type hxCounts = traffic.Counts
type hxLimits = traffic.Limits

var hxSecurity = regexp.MustCompile(`^[0-9]{6}\.(SH|SZ)$`)
var trialDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,8})?$`)

type hxTicket struct {
	Security string `json:"security"`
	Side     string `json:"side"`
	Method   string `json:"method"`
	Price    string `json:"price"`
	Qty      string `json:"qty"`
}

type hxOrderRules struct {
	kind string
	tick string
	lot  int64
}

func (o hxTicket) validate(rulesFor func(string) (hxOrderRules, error)) (float64, int64, error) {
	if !hxSecurity.MatchString(o.Security) {
		return 0, 0, errors.New("证券代码格式错误：需六位代码及 .SH 或 .SZ 后缀")
	}
	if o.Method != "limit" {
		return 0, 0, errors.New("委托方式错误：仅支持限价委托")
	}
	if o.Side != "B" && o.Side != "S" {
		return 0, 0, errors.New("买卖方向错误")
	}
	q, err := strconv.ParseInt(o.Qty, 10, 64)
	if err != nil || strconv.FormatInt(q, 10) != o.Qty || q <= 0 || q > 1000000 {
		return 0, 0, errors.New("委托数量错误：须为正整数且不超过 100 万")
	}
	if !trialDecimal.MatchString(o.Price) {
		return 0, 0, errors.New("委托价格错误：请输入正数限价")
	}
	price, _ := new(big.Rat).SetString(o.Price)
	if price.Sign() <= 0 {
		return 0, 0, errors.New("委托价格必须大于零")
	}
	rules, err := rulesFor(o.Security)
	if err != nil {
		return 0, 0, err
	}
	if rules.lot <= 0 {
		return 0, 0, errors.New("未取得证券每手数量")
	}
	if q%rules.lot != 0 {
		return 0, 0, fmt.Errorf("委托数量错误：%s 的整手委托数量须为 %d 的正整数倍", o.Security, rules.lot)
	}
	tick := rules.tick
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
