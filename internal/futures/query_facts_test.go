package futures

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func factFixture(t *testing.T, kind string) (CommandRegistration, TestQueryTarget, []byte) {
	t.Helper()
	c, target, standard := resultQueryFixture(t, kind)
	body := editBody(t, standard, func(m map[string]any) {
		p := m["payload"].(map[string]any)
		values := p["items"].([]any)[0].(map[string]any)
		values["captured_at"] = m["produced_at"]
		fields := map[string]string{}
		str := func(name, value string, size int) {
			b := make([]byte, size)
			copy(b, []byte(value))
			fields[name] = hex.EncodeToString(b)
		}
		double := func(name string, value any) {
			v, err := strconv.ParseFloat(value.(string), 64)
			if err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 8)
			binary.LittleEndian.PutUint64(b, math.Float64bits(v))
			fields[name] = hex.EncodeToString(b)
		}
		count := func(name string, value any) {
			b := make([]byte, 4)
			v, err := strconv.ParseUint(fmt.Sprint(value), 10, 32)
			if err != nil {
				t.Fatal(err)
			}
			binary.LittleEndian.PutUint32(b, uint32(v))
			fields[name] = hex.EncodeToString(b)
		}
		str("BrokerID", c.Scope.NativeBrokerID, 11)
		str("TradingDay", target.TradeDate, 9)
		issue, association, reason := "unknown_biz_type", "not_applicable", "missing_biz_type"
		if kind == "asset" {
			funds := values["futures"].(map[string]any)
			scope := funds["scope"].(map[string]any)
			scope["biz_type"] = nil
			fields["BizType"] = "00"
			str("AccountID", scope["account_id"].(string), 13)
			str("CurrencyID", scope["currency_id"].(string), 4)
			count("SettlementID", scope["settlement_id"])
			for key, field := range map[string]string{"balance": "Balance", "available": "Available", "curr_margin": "CurrMargin", "frozen_margin": "FrozenMargin", "frozen_cash": "FrozenCash", "frozen_commission": "FrozenCommission", "commission": "Commission", "position_profit": "PositionProfit", "close_profit": "CloseProfit", "deposit": "Deposit", "withdraw": "Withdraw"} {
				double(field, funds[key])
			}
		} else {
			str("InvestorID", c.Scope.InvestorID, 13)
			str("InstrumentID", values["symbol"].(string), 81)
			str("ExchangeID", values["exchange"].(string), 9)
			ids := values["native_ids"].(map[string]any)
			if kind == "order" {
				ids["order_sys_id"] = ""
			}
			for key, spec := range map[string]struct {
				name string
				size int
			}{"order_ref": {"OrderRef", 13}, "order_sys_id": {"OrderSysID", 21}, "trade_id": {"TradeID", 21}, "user_id": {"UserID", 16}} {
				if v, ok := ids[key]; ok {
					str(spec.name, v.(string), spec.size)
				}
			}
			delete(values, "gateway_order_id")
			delete(values, "client_order_id")
			fields["Direction"] = map[string]string{"B": "30", "S": "31"}[values["trade_side"].(string)]
			offset := map[string]string{"O": "30", "C": "31", "CT": "33", "CY": "34"}[values["offset_type"].(string)]
			association = "unassociated"
			if kind == "order" {
				issue, reason = "missing_order_sys_id", "order_association_pending"
				fields["CombOffsetFlag"], fields["CombHedgeFlag"] = offset+"00000000", "3100000000"
				double("LimitPrice", values["limit_price"])
				for key, field := range map[string]string{"order_qty": "VolumeTotalOriginal", "cum_filled_qty": "VolumeTraded", "leaves_qty": "VolumeTotal"} {
					count(field, values[key])
				}
			} else {
				issue, reason = "unknown_trade_type", "unsupported_native_trade_type"
				delete(values, "fill_id")
				values["native_trade_type"] = nil
				fields["TradeType"], fields["OffsetFlag"], fields["HedgeFlag"] = "00", offset, "31"
				double("Price", values["price"])
				count("Volume", values["qty"])
			}
		}
		digest, _ := json.Marshal(fields)
		p["representation"] = queryFactsRepresentation
		p["items"] = []any{map[string]any{"observation_id": "ctp-query-observation-v1-" + strings.Repeat("a", 64), "source_index": 0, "native": map[string]any{"format": "ctp.6.7.13.named-member-hex.le.v1", "collected_at": values["captured_at"], "fields_hex": fields, "fields_sha256": commandDigest(digest)}, "values": values, "quality": map[string]any{"state": "unresolved", "association": association, "issues": []any{issue}}, "ledger_eligible": false, "risk_eligible": false}}
		m["result_type"] = queryFactsResultType(c.Original.Action)
		a := m["adapter_context"].(map[string]any)
		a["query_evidence"].(map[string]any)["snapshot_applied"] = false
		a["standard_validation"] = map[string]any{"raw_completed": true, "facts_complete": true, "standard_status": "failed", "standard_reason": reason, "ledger_eligible": false, "risk_eligible": false, "coverage": map[string]any{"scope": "whole_result", "raw_rows": 1, "observed_rows": 1, "mapped_rows": 0, "unresolved_rows": 1}}
	})
	return c, target, body
}

func TestQueryFactsUnknownValuesIsolated(t *testing.T) {
	for _, kind := range []string{"asset", "order", "fill"} {
		t.Run(kind, func(t *testing.T) {
			c, target, raw := factFixture(t, kind)
			got := assembleReplyResult(c, target, [][]byte{raw, raw})
			if got.State != "facts_ready" || got.Facts == nil || got.Snapshot != nil || !got.ResponseValidated || got.NativeAuditVerified || got.OrderStateChanged || got.RetrySafe || pendingReplyResult(got) {
				t.Fatal(got)
			}
			if len(got.Facts.Items) != 1 || got.Facts.LedgerEligible || got.Facts.RiskEligible || got.Facts.StandardStatus != "failed" {
				t.Fatal(got.Facts)
			}
			q, _ := reportedQueryContext(c, target, raw)
			batch, _ := NewQueryBatch(q, 0, time.Second, DefaultBatchLimits())
			_, _ = batch.Accept(raw, 0)
			first, _ := batch.Candidate()
			first.Facts.Items[0].Native.FieldsHex["BrokerID"] = "bad"
			first.Facts.Coverage.RawRows = 0
			second, _ := batch.Candidate()
			if second.Facts.Items[0].Native.FieldsHex["BrokerID"] == "bad" || second.Facts.Coverage.RawRows != 1 {
				t.Fatal("mutable facts candidate")
			}
			v := second.Facts.Items[0].Values
			if kind == "asset" {
				array, _ := json.Marshal([]json.RawMessage{v})
				if _, err := DecodeAssets(array, batch.scope()); err == nil {
					t.Fatal("unknown funds became standard")
				}
			}
			if kind == "order" {
				if _, err := DecodeOrder(v, q.tradeScope()); err == nil {
					t.Fatal("unassociated order became standard")
				}
			}
			if kind == "fill" {
				if _, err := DecodeFill(v, q.tradeScope()); err == nil {
					t.Fatal("unknown fill became standard")
				}
			}
		})
	}
}

func factItem(m map[string]any) map[string]any {
	return m["payload"].(map[string]any)["items"].([]any)[0].(map[string]any)
}

func TestQueryFactsLocalRejectionWithoutSysID(t *testing.T) {
	c, target, raw := factFixture(t, "order")
	raw = editBody(t, raw, func(m map[string]any) {
		row := factItem(m)
		v := row["values"].(map[string]any)
		v["gateway_order_id"] = "local-rejected-order"
		v["gateway_status"] = "rejected"
		row["quality"].(map[string]any)["association"] = "verified"
	})
	got := assembleReplyResult(c, target, [][]byte{raw})
	if got.State != "facts_ready" || got.Snapshot != nil || got.Facts == nil || got.NativeAuditVerified || got.OrderStateChanged {
		t.Fatal(got)
	}
	row := got.Facts.Items[0]
	v, _ := parseReply(row.Values)
	if textField(v, "gateway_order_id") != "local-rejected-order" || row.Quality.State != "unresolved" || row.LedgerEligible || row.RiskEligible {
		t.Fatal("local identity lost or observation promoted", row)
	}
	for name, edit := range map[string]func(map[string]any){
		"verified without identity": func(m map[string]any) { delete(factItem(m)["values"].(map[string]any), "gateway_order_id") },
		"invented external identity": func(m map[string]any) {
			factItem(m)["values"].(map[string]any)["gateway_order_id"] = "external-ctp-v1-" + strings.Repeat("a", 64)
		},
		"unassociated with identity": func(m map[string]any) { factItem(m)["quality"].(map[string]any)["association"] = "unassociated" },
		"missing issue":              func(m map[string]any) { factItem(m)["quality"].(map[string]any)["issues"] = []any{"other"} },
		"mapped without sysid": func(m map[string]any) {
			q := factItem(m)["quality"].(map[string]any)
			q["state"], q["issues"] = "mapped", []any{}
			cov := m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)["coverage"].(map[string]any)
			cov["mapped_rows"], cov["unresolved_rows"] = 1, 0
		},
	} {
		t.Run(name, func(t *testing.T) {
			if result := assembleReplyResult(c, target, [][]byte{editBody(t, raw, edit)}); result.State != "invalid" || result.Facts != nil {
				t.Fatal(result)
			}
		})
	}
}

func TestQueryFactsContradictions(t *testing.T) {
	c, target, raw := factFixture(t, "fill")
	for name, edit := range map[string]func(map[string]any){
		"foreign session": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["query_evidence"].(map[string]any)["counter_session_id"] = "old"
		},
		"native mismatch": func(m map[string]any) {
			factItem(m)["native"].(map[string]any)["fields_hex"].(map[string]any)["BrokerID"] = "00"
		},
		"scope mismatch":   func(m map[string]any) { factItem(m)["values"].(map[string]any)["account_id"] = "990000000009" },
		"changed quantity": func(m map[string]any) { factItem(m)["values"].(map[string]any)["qty"] = 100 },
		"changed price":    func(m map[string]any) { factItem(m)["values"].(map[string]any)["price"] = "1" },
		"fake fill": func(m map[string]any) {
			factItem(m)["values"].(map[string]any)["fill_id"] = "ctp-fill-v2-" + strings.Repeat("a", 64)
		},
		"fake association": func(m map[string]any) { factItem(m)["values"].(map[string]any)["gateway_order_id"] = "invented" },
		"scope null flag":  func(m map[string]any) { factItem(m)["risk_eligible"] = nil },
		"eligible row":     func(m map[string]any) { factItem(m)["ledger_eligible"] = true },
		"eligible batch": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)["risk_eligible"] = true
		},
		"lost coverage": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)["coverage"].(map[string]any)["raw_rows"] = 2
		},
		"quality count": func(m map[string]any) {
			cov := m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)["coverage"].(map[string]any)
			cov["mapped_rows"], cov["unresolved_rows"] = 1, 0
		},
		"native incomplete": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)["raw_completed"] = false
		},
		"snapshot applied": func(m map[string]any) {
			m["adapter_context"].(map[string]any)["query_evidence"].(map[string]any)["snapshot_applied"] = true
		},
		"source gap":             func(m map[string]any) { factItem(m)["source_index"] = 1 },
		"fractional index":       func(m map[string]any) { factItem(m)["source_index"] = 0.1 },
		"unknown type defaulted": func(m map[string]any) { factItem(m)["values"].(map[string]any)["native_trade_type"] = "0" },
		"quality missing reason": func(m map[string]any) { factItem(m)["quality"].(map[string]any)["issues"] = []any{} },
		"false standard success": func(m map[string]any) {
			v := m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)
			v["standard_status"], v["standard_reason"] = "completed", nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := assembleReplyResult(c, target, [][]byte{editBody(t, raw, edit)})
			if got.State != "invalid" || got.Facts != nil || got.Snapshot != nil {
				t.Fatal(got)
			}
		})
	}
}

func factTwoPages(t *testing.T, raw []byte) ([]byte, []byte) {
	t.Helper()
	page := func(index int) []byte {
		return editBody(t, raw, func(m map[string]any) {
			m["message_id"] = fmt.Sprintf("facts-page-%d", index)
			m["chunk"] = map[string]any{"index": index, "is_last": index == 1}
			if index == 0 {
				m["status"] = "partial"
			}
			v := m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)
			v["coverage"] = map[string]any{"scope": "whole_result", "raw_rows": 2, "observed_rows": 2, "mapped_rows": 0, "unresolved_rows": 2}
			row := factItem(m)
			row["source_index"] = index
			row["observation_id"] = "ctp-query-observation-v1-" + strings.Repeat(strconv.Itoa(index), 64)
		})
	}
	return page(0), page(1)
}

func TestQueryFactsPaginationAndConflict(t *testing.T) {
	c, target, raw := factFixture(t, "order")
	first, last := factTwoPages(t, raw)
	if got := assembleReplyResult(c, target, [][]byte{last}); got.State != "collecting" || got.Facts != nil || !pendingReplyResult(got) {
		t.Fatal(got)
	}
	if got := assembleReplyResult(c, target, [][]byte{last, first, last}); got.State != "facts_ready" || len(got.Facts.Items) != 2 {
		t.Fatal(got)
	}
	changed := editBody(t, last, func(m map[string]any) { m["message"] = "changed" })
	if got := assembleReplyResult(c, target, [][]byte{first, last, changed}); got.State != "invalid" || got.Facts != nil {
		t.Fatal(got)
	}
	_, _, standard := resultQueryFixture(t, "order")
	if got := assembleReplyResult(c, target, [][]byte{first, standard}); got.State != "invalid" {
		t.Fatal("mixed business snapshot", got)
	}
	duplicate := editBody(t, last, func(m map[string]any) {
		factItem(m)["observation_id"] = "ctp-query-observation-v1-" + strings.Repeat("0", 64)
	})
	if got := assembleReplyResult(c, target, [][]byte{first, duplicate}); got.State != "invalid" {
		t.Fatal("duplicate observation", got)
	}
}

func TestQueryFactsEmptyAndFailureBoundaries(t *testing.T) {
	c, target, raw := factFixture(t, "order")
	empty := editBody(t, raw, func(m map[string]any) {
		m["payload"].(map[string]any)["items"] = []any{}
		v := m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)
		v["standard_status"], v["standard_reason"] = "completed", nil
		v["coverage"] = map[string]any{"scope": "whole_result", "raw_rows": 0, "observed_rows": 0, "mapped_rows": 0, "unresolved_rows": 0}
	})
	if got := assembleReplyResult(c, target, [][]byte{empty}); got.State != "facts_ready" || got.Facts.Items == nil || len(got.Facts.Items) != 0 || got.Snapshot != nil {
		t.Fatal("complete empty facts became missing/standard", got)
	}
	for _, stage := range []string{"before_enqueue", "queue_expired", "startup_recovery", "native_query_failed"} {
		t.Run(stage, func(t *testing.T) {
			failed := editBody(t, raw, func(m map[string]any) {
				m["status"], m["code"] = "failed", "QUERY_FAILED"
				delete(m, "chunk")
				delete(m["payload"].(map[string]any), "items")
				v := m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)
				delete(v, "coverage")
				v["raw_completed"], v["facts_complete"], v["standard_reason"] = false, false, stage
				e := evidence(m)
				e["failure_stage"], e["callback_error_id"] = stage, nil
				if stage == "before_enqueue" || stage == "startup_recovery" {
					e["ticket"] = nil
				}
				if stage == "before_enqueue" || stage == "queue_expired" {
					e["sdk_request_id"], e["sdk_return_code"] = nil, nil
				}
				if stage == "startup_recovery" {
					v["raw_completed"] = nil
				}
			})
			if got := assembleReplyResult(c, target, [][]byte{failed}); got.State != "failed" || !got.ResponseValidated || got.Facts != nil || got.Snapshot != nil {
				t.Fatal(got)
			}
			bad := editBody(t, failed, func(m map[string]any) { m["payload"].(map[string]any)["items"] = []any{} })
			if got := assembleReplyResult(c, target, [][]byte{bad}); got.State != "invalid" {
				t.Fatal("failure became empty success", got)
			}
		})
	}
	prod := c
	prod.Scope.Route.Env = "prod"
	prodRaw := editBody(t, raw, func(m map[string]any) { m["routing"].(map[string]any)["env"] = "prod" })
	if got := assembleReplyResult(prod, target, [][]byte{prodRaw}); got.State != "invalid" {
		t.Fatal("TEST representation enabled for production", got)
	}
}

func TestQueryFactsHistoricalRowSessionAndRawOnly(t *testing.T) {
	c, target, raw := factFixture(t, "order")
	historical := editBody(t, raw, func(m map[string]any) {
		v := factItem(m)["values"].(map[string]any)
		v["counter_session_id"] = "historical-order-session"
		delete(v, "captured_at")
	})
	got := assembleReplyResult(c, target, [][]byte{historical})
	if got.State != "facts_ready" || !bytes.Contains(got.Facts.Items[0].Values, []byte("historical-order-session")) {
		t.Fatal("historical row identity rewritten or rejected", got)
	}
	rawOnly := editBody(t, raw, func(m map[string]any) { factItem(m)["values"] = nil })
	got = assembleReplyResult(c, target, [][]byte{rawOnly})
	if got.State != "facts_ready" || !literal(got.Facts.Items[0].Values, "null") || got.Snapshot != nil {
		t.Fatal("raw-only unresolved observation lost", got)
	}
}

func TestQueryFactsPartialThenFailurePreservesFailure(t *testing.T) {
	c, target, raw := factFixture(t, "order")
	first, last := factTwoPages(t, raw)
	_, _, standard := resultQueryFixture(t, "order")
	for _, facts := range []bool{false, true} {
		failed := failureBody(t, standard)
		if facts {
			failed = editBody(t, raw, func(m map[string]any) {
				m["status"], m["code"] = "failed", "QUERY_FAILED"
				delete(m, "chunk")
				delete(m["payload"].(map[string]any), "items")
				v := m["adapter_context"].(map[string]any)["standard_validation"].(map[string]any)
				delete(v, "coverage")
				v["facts_complete"] = false
			})
		}
		got := assembleReplyResult(c, target, [][]byte{first, failed, first})
		if got.State != "failed" || got.Facts != nil || got.Snapshot != nil || !got.ResponseValidated {
			t.Fatal(got)
		}
		if got := assembleReplyResult(c, target, [][]byte{last, failed}); got.State != "invalid" {
			t.Fatal("failure replaced a success terminal", got)
		}
	}
}

func TestOCPrivateQueryFactsCandidate(t *testing.T) {
	dir := os.Getenv("RELAY_OC_QUERY_FACTS_DIRECTORY")
	if dir == "" {
		t.Skip("private offline candidate not configured")
	}
	for _, kind := range []string{"order", "fill", "asset"} {
		t.Run(kind, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, kind+".facts.json"))
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Messages        []json.RawMessage
				SourceRecordSHA string `json:"source_record_sha256"`
			}
			if err = json.Unmarshal(raw, &doc); err != nil || len(doc.Messages) == 0 {
				t.Fatal(err)
			}
			o, _ := parseReply(doc.Messages[0])
			var route QueryRoute
			_ = json.Unmarshal(o["routing"], &route)
			payload, _ := parseReply(o["payload"])
			var items []QueryFact
			_ = json.Unmarshal(payload["items"], &items)
			broker, err := factNativeText(items[0].Native.FieldsHex, "BrokerID", 11)
			if err != nil {
				t.Fatal(err)
			}
			scope := CommandScope{Route: route, NativeBrokerID: broker, InvestorID: route.AccountID, UserID: route.AccountID}
			command := map[string]any{"protocol": "relay.stream.v1", "message_type": "command", "message_id": textField(o, "origin_message_id"), "action": textField(o, "action"), "request_id": textField(o, "request_id"), "correlation_id": textField(o, "correlation_id"), "idempotency_key": textField(o, "idempotency_key"), "sent_at": textField(o, "produced_at"), "payload": map[string]any{"account_id": route.AccountID, "product_type": "futures", "schema_version": "ctp.f0.draft.2"}}
			cmdRaw, _ := json.Marshal(command)
			cmd, err := DecodeCommand(cmdRaw, scope, "cmd.query")
			if err != nil {
				t.Fatal(err)
			}
			adapter, _ := parseReply(o["adapter_context"])
			evidence, _ := parseReply(adapter["query_evidence"])
			gen, _ := nullableInteger(evidence["connection_generation"])
			target := publicationTarget()
			target.CounterSessionID = textField(evidence, "counter_session_id")
			target.TradeDate = textField(payload, "trade_date")
			target.ConnectionGeneration = *gen
			pages := [][]byte{}
			for i := len(doc.Messages) - 1; i >= 0; i-- {
				pages = append(pages, doc.Messages[i])
			}
			got := assembleReplyResult(CommandRegistration{CommandID: 1, Scope: scope, Original: cmd}, target, pages)
			if got.State != "facts_ready" || got.Snapshot != nil || got.Facts == nil {
				t.Fatalf("%s: %s", got.State, got.Message)
			}
			want := map[string]int{"order": 73, "fill": 38, "asset": 1}[kind]
			if len(got.Facts.Items) != want {
				t.Fatal("row loss")
			}
			// Compare all named native members against the previously supplied audit,
			// not the candidate's self-reported coverage or verification summary.
			path := filepath.Join(filepath.Dir(dir), "oc_ctp_feitai_r26_acceptance", "selected-native-audit.jsonl.gz")
			compressed, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer compressed.Close()
			reader, err := gzip.NewReader(compressed)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			decoder := json.NewDecoder(reader)
			found := false
			for {
				var rec struct {
					SHA    string `json:"sha256"`
					Record struct {
						Entry struct {
							Raw struct {
								Rows []struct {
									Fields map[string]string `json:"fields_hex"`
									At     string            `json:"collected_at"`
								}
							}
						}
					}
				}
				err := decoder.Decode(&rec)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if rec.SHA != doc.SourceRecordSHA {
					continue
				}
				found = true
				if len(rec.Record.Entry.Raw.Rows) != want {
					t.Fatal("source row count")
				}
				for i, row := range got.Facts.Items {
					a, _ := json.Marshal(row.Native.FieldsHex)
					b, _ := json.Marshal(rec.Record.Entry.Raw.Rows[i].Fields)
					if !bytes.Equal(a, b) || row.Native.CollectedAt != rec.Record.Entry.Raw.Rows[i].At {
						t.Fatalf("source row %d changed", i)
					}
				}
			}
			if !found {
				t.Fatal("source audit not found")
			}
		})
	}
}
