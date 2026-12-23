package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

var debitValue = regexp.MustCompile(`^-?[0-9]{1,12}(\.[0-9]{1,6})?$`)
var debitRef = regexp.MustCompile(`^[0-9]{10}$`)

type debitRow map[string]string

// Missing numeric evidence is not zero. Limit inputs before converting to cents.
func debitMoney(s string) (int64, error) {
	if !debitValue.MatchString(s) {
		return 0, errors.New("missing or invalid broker amount")
	}
	return parseBrokerMoneyCents(s)
}

// The export filename is only a locator. Check the embedded identity on
// every row, even outside the reviewed day. Never infer a new account route.
func brokerETFDebits(prefix string) ledger.ETFDebitReview {
	return func(account, day string, obs []ledger.ETFPurchaseObservation) (map[string]any, error) {
		data := map[string][]debitRow{}
		hashes := map[string]string{}
		var native string
		for _, name := range []string{"资金", "资金流水", "委托", "成交", "交割单"} {
			file, hash, err := readBrokerCSV(prefix + "_" + name + ".csv")
			if err != nil {
				return nil, err
			}
			hashes[name] = hash
			if len(file.index) != len(file.header) {
				return nil, fmt.Errorf("%s: duplicate column", name)
			}
			date, owner := "日期", "客户号"
			switch name {
			case "资金":
				date = "交易日"
			case "资金流水":
				date, owner = "交易日期", "投资者"
			case "交割单":
				date = "成交日期"
			}
			for i, row := range file.rows {
				// Huaxin may omit 资金余额 while still advertising it in the header.
				if name == "资金流水" && len(row) == 13 && len(file.header) == 14 && file.header[11] == "资金余额" &&
					file.header[12] == "操作摘要" && file.header[13] == "" && row[12] == "" {
					row = append(row, "")
					row[11], row[12] = "", row[11]
				}
				id, err := file.value(row, owner)
				if err != nil || id != account || len(row) != len(file.header) {
					return nil, fmt.Errorf("%s:%d account or layout mismatch", name, i+2)
				}
				if name == "资金流水" {
					fund, err := file.value(row, "资金账户")
					if err != nil || fund == "" || native != "" && native != fund {
						return nil, errors.New("inconsistent broker cash account")
					}
					native = fund
				}
				d, err := file.value(row, date)
				if err != nil {
					return nil, err
				}
				if _, err = time.Parse("20060102", d); err != nil {
					return nil, err
				}
				if d != day && name != "资金" {
					continue
				}
				values := debitRow{}
				for k, j := range file.index {
					values[k] = strings.TrimSpace(row[j])
				}
				data[name] = append(data[name], values)
			}
		}
		proof, err := matchETFDebits(day, native, obs, data)
		if err != nil {
			return nil, err
		}
		proof["source_sha256"] = hashes
		return proof, nil
	}
}

func matchETFDebits(day, native string, obs []ledger.ETFPurchaseObservation, data map[string][]debitRow) (map[string]any, error) {
	invalid := errors.New("ETF purchase evidence missing, duplicated or inconsistent")
	type purchase struct {
		ledger.ETFPurchaseObservation
		clock                              string
		amount                             int64
		ordered, executed, debited, issued bool
		components                         int
	}
	orders := map[string]*purchase{}
	for _, o := range obs {
		// Only the observed SSE Huaxin encoding. Never match on a suffix alone.
		ref, ok := strings.CutPrefix(o.Order, "external-huaxin-"+native+"-11001")
		at := time.UnixMilli(o.Matched).In(timeutil.Location())
		cents, err := debitMoney(o.Price)
		if !ok || !debitRef.MatchString(ref) || orders[ref] != nil || at.Format("20060102") != day || cents <= 0 || err != nil || o.Quantity <= 0 {
			return nil, invalid
		}
		orders[ref] = &purchase{ETFPurchaseObservation: o, clock: at.Format("15:04:05"), amount: cents}
	}
	for _, r := range data["委托"] {
		if r["方向"] != "ETF申购" {
			continue
		}
		p := orders[r["委托编号"]]
		cents, err := debitMoney(r["成交金额"])
		if p == nil || p.ordered || err != nil || p.amount != cents || r["代码"] != p.Symbol+".SH" ||
			r["时间"] != p.clock || r["委托状态"] != "全部成交" || r["委托量"] != strconv.FormatInt(p.Quantity, 10) ||
			r["已成交数量"] != r["委托量"] || r["未成交数量"] != "0" {
			return nil, invalid
		}
		p.ordered = true
	}
	// Execution IDs on the broker's cash rows are truncated. Use the full
	// order identity, time and amount, and reconcile delivery as a multiset.
	type line struct {
		symbol, clock, qty string
		amount             int64
	}
	lines := map[line]int{}
	for _, r := range data["成交"] {
		if r["方向"] != "ETF申购" {
			continue
		}
		p := orders[r["委托编号"]]
		cents, err := debitMoney(r["成交金额"])
		qty, e := strconv.ParseUint(r["成交量"], 10, 63)
		if p == nil || err != nil || e != nil || r["代码"] == "" {
			return nil, invalid
		}
		if qty == 0 {
			part, ok := strings.CutPrefix(r["成交编号"], "现金替代:")
			if !ok || len(part) < 7 || !strings.HasPrefix(p.Fill, part) || r["代码"] != p.Symbol+".SH" ||
				r["时间"] != p.clock || p.executed || cents != p.amount {
				return nil, invalid
			}
			p.executed = true
		} else {
			if cents != 0 {
				return nil, invalid
			}
			if r["代码"] == p.Symbol+".SH" {
				if p.issued || int64(qty) != p.Quantity {
					return nil, invalid
				}
				p.issued = true
			}
			p.components++
		}
		lines[line{r["代码"], r["时间"], r["成交量"], cents}]++
	}
	var debit, commission, transfer int64
	type charge struct {
		code     string
		transfer bool
		amount   int64
	}
	charges := map[charge]int{}
	for _, r := range data["交割单"] {
		if r["方向"] != "ETF申购" {
			continue
		}
		amount, e1 := debitMoney(r["成交金额"])
		comm, e2 := debitMoney(r["实收佣金"])
		fee, e3 := debitMoney(r["过户费"])
		net, e4 := debitMoney(r["实付金额"])
		k := line{r["代码"], r["成交时间"], r["成交数量"], amount}
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || comm < 0 || fee < 0 || lines[k] <= 0 || net != -amount-comm-fee {
			return nil, invalid
		}
		lines[k]--
		if comm > 0 {
			charges[charge{brokerCode(k.symbol), false, comm}]++
		}
		if fee > 0 {
			charges[charge{brokerCode(k.symbol), true, fee}]++
		}
		debit += amount
		commission += comm
		transfer += fee
	}
	for _, n := range lines {
		if n != 0 {
			return nil, invalid
		}
	}
	var prior string
	var opening, closing, net, paid int64
	seen := map[string]bool{}
	for _, r := range data["资金"] {
		d := r["交易日"]
		if seen[d] {
			return nil, invalid
		}
		seen[d] = true
		v, err := debitMoney(r["客户资金"])
		if err != nil {
			return nil, invalid
		}
		if d == day {
			closing = v
		}
		if d < day && d > prior {
			prior, opening = d, v
		}
	}
	if prior == "" || !seen[day] {
		return nil, invalid
	}
	ids := map[string]bool{}
	for _, r := range data["资金流水"] {
		in, e1 := debitMoney(r["入金"])
		out, e2 := debitMoney(r["出金"])
		id := r["流水号"]
		if e1 != nil || e2 != nil || in < 0 || out < 0 || id == "" || ids[id] {
			return nil, invalid
		}
		ids[id] = true
		net += in - out
		summary, ref, _ := strings.Cut(r["操作摘要"], "，申报委托号")
		p := orders[ref]
		if r["业务科目"] == "ETF申购替代现金划出" {
			if p == nil || p.debited || in != 0 || out != p.amount || r["股票代码"] != p.Symbol || summary != p.Symbol+"ETF申购替代现金" {
				return nil, invalid
			}
			p.debited = true
			paid += out
		} else if p != nil {
			code := r["股票代码"]
			isTransfer := summary == code+"ETF申购过户费"
			k := charge{code, isTransfer, out}
			if in != 0 || (!isTransfer && (summary != p.Symbol+"ETF申购" || code != p.Symbol)) || charges[k] <= 0 {
				return nil, invalid
			}
			charges[k]--
		}
	}
	for _, p := range orders {
		if !p.ordered || !p.executed || !p.debited || !p.issued || p.components != p.Transfers {
			return nil, invalid
		}
	}
	for _, n := range charges {
		if n != 0 {
			return nil, invalid
		}
	}
	if debit <= 0 || debit != paid || opening+net != closing {
		return nil, invalid
	}
	return map[string]any{"cash_substitution_debit": formatCents(debit), "commission": formatCents(commission),
		"transfer_fees": formatCents(transfer), "total_debit": formatCents(debit + commission + transfer), "orders": len(orders),
		"broker_day_cash_delta": formatCents(net), "cash_bridge_verified": true, "final_adjustments_verified": false}, nil
}
