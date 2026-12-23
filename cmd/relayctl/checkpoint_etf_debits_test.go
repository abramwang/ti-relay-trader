package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ti-relay-trader/internal/ledger"
	"ti-relay-trader/internal/timeutil"
)

func TestCheckpointReviewBrokerDebits(t *testing.T) {
	prefix := filepath.Join(t.TempDir(), "not-the-account")
	files := map[string]string{
		"资金": `客户号,交易日,客户资金
demo,20250109,1000
demo,20250110,980.45
`,
		"资金流水": `交易日期,交易时间,资金账户,流水号,股票代码,股票名称,业务科目,投资者,名称,入金,出金,资金余额,操作摘要,
20250110,19:00:00,native,f1,588000,,ETF申购替代现金划出,demo,,0,19.2,588000ETF申购替代现金，申报委托号0000000008,
20250110,19:00:00,native,f2,588000,,unknown type,demo,,0,0.30,588000ETF申购，申报委托号0000000008,
20250110,19:00:00,native,f3,688000,,unknown type,demo,,0,0.05,688000ETF申购过户费，申报委托号0000000008,
`,
		"委托": `客户号,日期,方向,代码,时间,委托状态,委托量,已成交数量,未成交数量,委托编号,成交金额
demo,20250110,ETF申购,588000.SH,10:00:00,全部成交,1000,1000,0,0000000008,19.20
`,
		"成交": `客户号,日期,方向,代码,时间,委托编号,成交金额,成交量,成交编号
demo,20250110,ETF申购,588000.SH,10:00:00,0000000008,19.20,0,现金替代:1234567
demo,20250110,ETF申购,588000.SH,00:00:00,0000000008,0,1000,100
demo,20250110,ETF申购,688000.SH,10:00:00,0000000008,0,30,101
`,
		"交割单": `客户号,成交日期,方向,代码,成交时间,成交数量,成交金额,实收佣金,过户费,实付金额
demo,20250110,ETF申购,588000.SH,10:00:00,0,19.20,0,0,-19.20
demo,20250110,ETF申购,588000.SH,00:00:00,1000,0,0.30,0,-0.30
demo,20250110,ETF申购,688000.SH,10:00:00,30,0,0,0.05,-0.05
`,
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(prefix+"_"+name+".csv", []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for n, b := range files {
		write(n, b)
	}
	obs := []ledger.ETFPurchaseObservation{{Order: "external-huaxin-native-110010000000008", Fill: "123456789", Symbol: "588000",
		Quantity: 1000, Price: "19.2", Matched: time.Date(2025, 1, 10, 10, 0, 0, 0, timeutil.Location()).UnixMilli(), Transfers: 2}}
	check := brokerETFDebits(prefix)
	result, err := check("demo", "20250110", obs)
	if err != nil || result["total_debit"] != "19.55" || result["cash_substitution_debit"] != "19.20" ||
		result["final_adjustments_verified"] != false || len(result["source_sha256"].(map[string]string)) != 5 {
		t.Fatalf("proof=%v err=%v", result, err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"资金", "980.45", "980.44"},
		{"委托", "demo", "other"},
		{"委托", "0000000008", "0000000009"},
		{"成交", "现金替代:1234567", "现金替代:7654321"},
		{"成交", "19.20,0", "19.20,1"},
		{"交割单", "-19.20", "-19.21"},
		{"交割单", "demo,20250110,ETF申购,688000.SH,10:00:00,30,0,0,0.05,-0.05\n", ""},
		{"资金流水", "native,f1", "another,f1"},
		{"资金流水", "f2", "f1"},
		{"资金流水", "ETF申购替代现金划出", "unknown type"},
		{"资金流水", "688000,,unknown", "688001,,unknown"},
		{"资金流水", "19.2,", "19.201,"},
	} {
		b := files[tc.name]
		write(tc.name, strings.Replace(b, tc.from, tc.to, 1))
		if _, err := check("demo", "20250110", obs); err == nil {
			t.Errorf("accepted %s: %s -> %s", tc.name, tc.from, tc.to)
		}
		write(tc.name, b)
	}
}
