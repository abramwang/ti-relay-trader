package futures

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const queryFactsRepresentation = "ctp.query_facts.v1"

var observationIDPattern = regexp.MustCompile(`^ctp-query-observation-v1-[0-9a-f]{64}$`)
var nativeMemberPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type FactsCoverage struct {
	Scope          string `json:"scope"`
	RawRows        Count  `json:"raw_rows"`
	ObservedRows   Count  `json:"observed_rows"`
	MappedRows     Count  `json:"mapped_rows"`
	UnresolvedRows Count  `json:"unresolved_rows"`
}

type FactsValidation struct {
	RawCompleted   *bool          `json:"raw_completed"`
	FactsComplete  bool           `json:"facts_complete"`
	OutputComplete *bool          `json:"output_complete,omitempty"`
	StandardStatus string         `json:"standard_status"`
	StandardReason *string        `json:"standard_reason"`
	LedgerEligible bool           `json:"ledger_eligible"`
	RiskEligible   bool           `json:"risk_eligible"`
	Coverage       *FactsCoverage `json:"coverage,omitempty"`
}

type QueryFact struct {
	ObservationID string `json:"observation_id"`
	SourceIndex   Count  `json:"source_index"`
	Native        struct {
		Format       string            `json:"format"`
		CollectedAt  string            `json:"collected_at"`
		FieldsHex    map[string]string `json:"fields_hex"`
		FieldsSHA256 string            `json:"fields_sha256"`
	} `json:"native"`
	Values  json.RawMessage `json:"values"`
	Quality struct {
		State       string   `json:"state"`
		Association string   `json:"association"`
		Issues      []string `json:"issues"`
	} `json:"quality"`
	LedgerEligible bool `json:"ledger_eligible"`
	RiskEligible   bool `json:"risk_eligible"`
}

// QueryFacts is a complete delivery of observations, never an economic snapshot.
// Even mapped rows are isolated until a separate business interpretation exists.
type QueryFacts struct {
	Representation string `json:"representation"`
	FactsValidation
	Items []QueryFact `json:"items"`
}

func queryFactsResultType(action string) string {
	switch action {
	case "order.list.query":
		return "order_facts_page"
	case "fill.list.query":
		return "fill_facts_page"
	case "account.asset.query":
		return "asset_facts_page"
	}
	return ""
}

func sameFactsValidation(a, b *FactsValidation) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func cloneQueryFacts(f *QueryFacts) *QueryFacts {
	raw, _ := json.Marshal(f)
	var copy QueryFacts
	_ = json.Unmarshal(raw, &copy)
	return &copy
}

func decodeQueryFactsPage(o rawObject, c QueryContext) (queryPage, error) {
	bad := func() (queryPage, error) { return queryPage{}, fmt.Errorf("invalid isolated query facts") }
	if c.Route.Env != "test" {
		return bad()
	}
	p, err := shape(o["payload"], []string{"product_type", "schema_version", "representation"}, []string{"account_id", "trade_date", "items"})
	if err != nil || textField(p, "product_type") != "futures" || textField(p, "schema_version") != "ctp.f0.draft.2" || textField(p, "representation") != queryFactsRepresentation {
		return bad()
	}
	if _, ok := p["account_id"]; ok && textField(p, "account_id") != c.Route.AccountID {
		return bad()
	}
	if _, ok := p["trade_date"]; ok && (!validDay(textField(p, "trade_date")) || textField(p, "trade_date") != c.TradeDate) {
		return bad()
	}
	a, err := shape(o["adapter_context"], []string{"query_evidence", "standard_validation"}, nil)
	if err != nil {
		return bad()
	}
	e, err := shape(a["query_evidence"], []string{"ticket", "sdk_request_id", "sdk_return_code", "callback_error_id", "connection_generation", "counter_session_id", "snapshot_applied"}, []string{"failure_stage"})
	if err != nil || !literal(e["snapshot_applied"], "false") || textField(e, "counter_session_id") != c.CounterSessionID {
		return bad()
	}
	ticket := textField(e, "ticket")
	if ticket != c.Ticket || (ticket == "" && !literal(e["ticket"], "null")) {
		return bad()
	}
	request, e1 := nullableInteger(e["sdk_request_id"])
	generation, e2 := nullableInteger(e["connection_generation"])
	syncCode, e3 := nullableInteger(e["sdk_return_code"])
	callback, e4 := nullableInteger(e["callback_error_id"])
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || !sameInteger(request, c.SDKRequestID) || !sameInteger(generation, c.ConnectionGeneration) {
		return bad()
	}
	stage := textField(e, "failure_stage")
	if _, present := e["failure_stage"]; present && !validID(stage) {
		return bad()
	}
	v, err := shape(a["standard_validation"], []string{"raw_completed", "facts_complete", "standard_status", "standard_reason", "ledger_eligible", "risk_eligible"}, []string{"coverage", "output_complete"})
	if err != nil {
		return bad()
	}
	for _, key := range []string{"raw_completed", "facts_complete"} {
		if key == "raw_completed" && stage == "startup_recovery" && literal(v[key], "null") {
			continue
		}
		if !literal(v[key], "true") && !literal(v[key], "false") {
			return bad()
		}
	}
	if !literal(v["ledger_eligible"], "false") || !literal(v["risk_eligible"], "false") || !oneOf(textField(v, "standard_status"), "completed", "failed") {
		return bad()
	}
	if (textField(v, "standard_status") == "completed" && !literal(v["standard_reason"], "null")) || (textField(v, "standard_status") == "failed" && !validID(textField(v, "standard_reason"))) {
		return bad()
	}
	if raw, ok := v["output_complete"]; ok && !literal(raw, "true") && !literal(raw, "false") {
		return bad()
	}
	var validation FactsValidation
	if json.Unmarshal(a["standard_validation"], &validation) != nil {
		return bad()
	}
	page := queryPage{messageID: textField(o, "message_id"), code: textField(o, "code"), failed: textField(o, "status") == "failed", facts: &validation}
	if page.failed {
		_, items := p["items"]
		_, chunk := o["chunk"]
		if page.code != "QUERY_FAILED" || items || chunk || validation.FactsComplete || validation.Coverage != nil || validation.StandardStatus != "failed" || (validation.OutputComplete != nil && *validation.OutputComplete) {
			return bad()
		}
		if stage == "startup_recovery" {
			if !literal(v["raw_completed"], "null") || request == nil || generation == nil || callback != nil || !validDay(textField(p, "trade_date")) {
				return bad()
			}
		} else if (ticket == "" || stage == "before_enqueue") && (ticket != "" || stage != "before_enqueue" || request != nil || syncCode != nil || callback != nil) {
			return bad()
		}
		if stage == "queue_expired" && (request != nil || syncCode != nil || callback != nil) {
			return bad()
		}
		return page, nil
	}
	status := textField(o, "status")
	if !oneOf(status, "partial", "completed") || page.code != "OK" || ticket == "" || request == nil || generation == nil || syncCode == nil || *syncCode != 0 || (callback != nil && *callback != 0) || stage != "" || !validDay(textField(p, "trade_date")) || !literal(v["raw_completed"], "true") || !validation.FactsComplete || (validation.OutputComplete != nil && !*validation.OutputComplete) {
		return bad()
	}
	if _, err := shape(v["coverage"], []string{"scope", "raw_rows", "observed_rows", "mapped_rows", "unresolved_rows"}, nil); err != nil {
		return bad()
	}
	cov := validation.Coverage
	if cov == nil || cov.Scope != "whole_result" || cov.RawRows != cov.ObservedRows || int64(cov.MappedRows)+int64(cov.UnresolvedRows) != int64(cov.RawRows) || int(cov.RawRows) > maxSnapshotRows {
		return bad()
	}
	if validation.StandardStatus == "completed" && cov.UnresolvedRows != 0 {
		return bad()
	}
	chunk, err := shape(o["chunk"], []string{"index", "is_last"}, nil)
	if err != nil {
		return bad()
	}
	var index Count
	if index.UnmarshalJSON(chunk["index"]) != nil || !literal(chunk["is_last"], strconv.FormatBool(status == "completed")) {
		return bad()
	}
	page.index, page.last = int(index), status == "completed"
	if literal(p["items"], "null") || json.Unmarshal(p["items"], &page.items) != nil || page.items == nil || len(page.items) > int(cov.RawRows) {
		return bad()
	}
	for _, raw := range page.items {
		if _, err := decodeQueryFact(raw, c); err != nil {
			return queryPage{}, err
		}
	}
	return page, nil
}

func completeQueryFacts(items []json.RawMessage, v FactsValidation, c QueryContext) (*QueryFacts, error) {
	if v.Coverage == nil || len(items) != int(v.Coverage.RawRows) {
		return nil, fmt.Errorf("facts coverage does not cover all native rows")
	}
	f := &QueryFacts{Representation: queryFactsRepresentation, FactsValidation: v, Items: make([]QueryFact, 0, len(items))}
	seen := map[string]bool{}
	mapped := Count(0)
	for index, raw := range items {
		row, err := decodeQueryFact(raw, c)
		if err != nil {
			return nil, err
		}
		if int(row.SourceIndex) != index || seen[row.ObservationID] {
			return nil, fmt.Errorf("facts source indices or observation IDs are not unique and contiguous")
		}
		seen[row.ObservationID] = true
		if row.Quality.State == "mapped" {
			mapped++
		}
		f.Items = append(f.Items, row)
	}
	if mapped != v.Coverage.MappedRows {
		return nil, fmt.Errorf("facts quality count mismatch")
	}
	return f, nil
}

func factNativeText(fields map[string]string, name string, size int) (string, error) {
	raw, err := hex.DecodeString(fields[name])
	if err != nil || len(raw) != size {
		return "", fmt.Errorf("invalid native %s width", name)
	}
	if i := bytes.IndexByte(raw, 0); i >= 0 {
		raw = raw[:i]
	}
	value := strings.Trim(string(raw), " ")
	if !native(value, size-1, true) {
		return "", fmt.Errorf("invalid native %s encoding", name)
	}
	return value, nil
}

func decodeQueryFact(raw []byte, c QueryContext) (QueryFact, error) {
	bad := func(reason string) (QueryFact, error) {
		return QueryFact{}, fmt.Errorf("invalid query fact: %s", reason)
	}
	o, err := shape(raw, []string{"observation_id", "source_index", "native", "values", "quality", "ledger_eligible", "risk_eligible"}, nil)
	if err != nil || !literal(o["ledger_eligible"], "false") || !literal(o["risk_eligible"], "false") {
		return bad("shape or eligibility")
	}
	n, err := shape(o["native"], []string{"format", "collected_at", "fields_hex", "fields_sha256"}, nil)
	if err != nil || textField(n, "format") != "ctp.6.7.13.named-member-hex.le.v1" || !validTime(textField(n, "collected_at")) {
		return bad("native evidence")
	}
	if _, err = shape(o["quality"], []string{"state", "association", "issues"}, nil); err != nil {
		return bad("quality shape")
	}
	var row QueryFact
	if json.Unmarshal(raw, &row) != nil || !observationIDPattern.MatchString(row.ObservationID) || len(row.Native.FieldsHex) == 0 || row.Quality.Issues == nil {
		return bad("fields")
	}
	memberBytes, err := parseReply(n["fields_hex"])
	if err != nil {
		return bad("hex members")
	}
	for key, value := range row.Native.FieldsHex {
		if !nativeMemberPattern.MatchString(key) || value != strings.ToLower(value) || literal(memberBytes[key], "null") {
			return bad("hex member")
		}
		if _, err := hex.DecodeString(value); err != nil {
			return bad("hex bytes")
		}
	}
	canonical, _ := json.Marshal(row.Native.FieldsHex)
	if commandDigest(canonical) != row.Native.FieldsSHA256 {
		return bad("native fields digest")
	}
	broker, err := factNativeText(row.Native.FieldsHex, "BrokerID", 11)
	if err != nil || broker != c.NativeBrokerID {
		return bad("native broker")
	}
	day, err := factNativeText(row.Native.FieldsHex, "TradingDay", 9)
	if err != nil || day != c.TradeDate {
		return bad("native TradingDay")
	}
	if isTradeQuery(c.Action) {
		investor, err := factNativeText(row.Native.FieldsHex, "InvestorID", 13)
		if err != nil || investor != c.NativeInvestorID {
			return bad("native investor")
		}
	}
	if !oneOf(row.Quality.State, "mapped", "unresolved") || !oneOf(row.Quality.Association, "verified", "unassociated", "not_applicable") {
		return bad("quality enum")
	}
	issues := map[string]bool{}
	for _, issue := range row.Quality.Issues {
		if !validID(issue) || issues[issue] {
			return bad("quality issue")
		}
		issues[issue] = true
	}
	if (row.Quality.State == "mapped") != (len(issues) == 0) || (row.Quality.State == "mapped" && (row.Quality.Association == "unassociated" || literal(row.Values, "null"))) {
		return bad("quality contradiction")
	}
	if err := validateFactValues(row, c); err != nil {
		return bad(err.Error())
	}
	return row, nil
}

func validateFactValues(row QueryFact, c QueryContext) error {
	bad := func() error { return fmt.Errorf("known values, native identity or quality disagree") }
	if literal(row.Values, "null") {
		return nil
	}
	v, err := parseReply(row.Values)
	if err != nil || textField(v, "account_id") != c.Route.AccountID {
		return bad()
	}
	if _, present := v["captured_at"]; present && textField(v, "captured_at") != row.Native.CollectedAt {
		return bad()
	}
	issues := row.Quality.Issues
	if row.Quality.Association == "unassociated" {
		for _, key := range []string{"gateway_order_id", "client_order_id"} {
			if _, ok := v[key]; ok {
				return bad()
			}
		}
	}
	fields := row.Native.FieldsHex
	if c.Action == "account.asset.query" {
		if row.Quality.Association != "not_applicable" {
			return bad()
		}
		array, _ := json.Marshal([]json.RawMessage{row.Values})
		if _, err := decodeAssetValues(array, SnapshotScope{AccountID: c.Route.AccountID, TradeDate: c.TradeDate, NativeBrokerID: c.NativeBrokerID}, true); err != nil {
			return err
		}
		funds, _ := parseReply(v["futures"])
		scope, _ := parseReply(funds["scope"])
		for key, field := range map[string]string{"account_id": "AccountID", "currency_id": "CurrencyID"} {
			size := 13
			if key == "currency_id" {
				size = 4
			}
			native, err := factNativeText(fields, field, size)
			if err != nil || textField(scope, key) != native {
				return bad()
			}
		}
		biz, err := hex.DecodeString(fields["BizType"])
		if err != nil || len(biz) != 1 {
			return bad()
		}
		if biz[0] == 0 {
			if !literal(scope["biz_type"], "null") || row.Quality.State != "unresolved" || !oneOf("unknown_biz_type", issues...) {
				return bad()
			}
		} else if textField(scope, "biz_type") != string(biz) {
			return bad()
		}
		for key, field := range map[string]string{"balance": "Balance", "available": "Available", "curr_margin": "CurrMargin", "frozen_margin": "FrozenMargin", "frozen_cash": "FrozenCash", "frozen_commission": "FrozenCommission", "commission": "Commission", "position_profit": "PositionProfit", "close_profit": "CloseProfit", "deposit": "Deposit", "withdraw": "Withdraw"} {
			if !factDoubleMatches(fields[field], textField(funds, key)) {
				return bad()
			}
		}
		if !factCountMatches(fields["SettlementID"], scope["settlement_id"]) {
			return bad()
		}
		return nil
	}
	if row.Quality.Association == "not_applicable" {
		return bad()
	}
	kind := "order"
	if c.Action == "fill.list.query" {
		kind = "fill"
	}
	if _, err := decodeTradeValues(row.Values, c.tradeScope(), kind, true); err != nil {
		return err
	}
	ids, _ := parseReply(v["native_ids"])
	for key, spec := range map[string]struct {
		name string
		size int
	}{"order_ref": {"OrderRef", 13}, "order_sys_id": {"OrderSysID", 21}, "trade_id": {"TradeID", 21}, "user_id": {"UserID", 16}} {
		if _, ok := ids[key]; !ok {
			continue
		}
		native, err := factNativeText(fields, spec.name, spec.size)
		if err != nil || textField(ids, key) != native {
			return bad()
		}
	}
	for key, spec := range map[string]struct {
		name string
		size int
	}{"symbol": {"InstrumentID", 81}, "exchange": {"ExchangeID", 9}} {
		native, err := factNativeText(fields, spec.name, spec.size)
		if err != nil || textField(v, key) != native {
			return bad()
		}
	}
	if fields["Direction"] != map[string]string{"B": "30", "S": "31"}[textField(v, "trade_side")] {
		return bad()
	}
	if row.Quality.State == "mapped" && (row.Quality.Association != "verified" || !validID(textField(v, "gateway_order_id"))) {
		return bad()
	}
	offsetField, hedgeField := "CombOffsetFlag", "CombHedgeFlag"
	if kind == "fill" {
		offsetField, hedgeField = "OffsetFlag", "HedgeFlag"
	}
	offset, e1 := hex.DecodeString(fields[offsetField])
	hedge, e2 := hex.DecodeString(fields[hedgeField])
	if e1 != nil || e2 != nil || len(offset) == 0 || len(hedge) == 0 || offset[0] != map[string]byte{"O": '0', "C": '1', "CT": '3', "CY": '4'}[textField(v, "offset_type")] || hedge[0] != '1' {
		return bad()
	}
	if kind == "order" {
		var order OrderRow
		if json.Unmarshal(row.Values, &order) != nil {
			return bad()
		}
		if err := validateOrderValues(order); err != nil {
			return err
		}
		if !factDoubleMatches(fields["LimitPrice"], textField(v, "limit_price")) {
			return bad()
		}
		for key, field := range map[string]string{"order_qty": "VolumeTotalOriginal", "cum_filled_qty": "VolumeTraded", "leaves_qty": "VolumeTotal"} {
			if !factCountMatches(fields[field], v[key]) {
				return bad()
			}
		}
		if order.NativeIDs.OrderSysID == "" {
			// A local rejection can retain its registered identity without ever
			// receiving an exchange ID. This is still an unresolved observation.
			if row.Quality.State != "unresolved" || !oneOf("missing_order_sys_id", issues...) ||
				(row.Quality.Association == "verified" && !validID(order.GatewayOrderID)) {
				return bad()
			}
		}
	} else {
		var fill FillRow
		if json.Unmarshal(row.Values, &fill) != nil {
			return bad()
		}
		if err := validateFillValues(fill); err != nil {
			return err
		}
		if !factDoubleMatches(fields["Price"], textField(v, "price")) || !factCountMatches(fields["Volume"], v["qty"]) {
			return bad()
		}
		typ, err := hex.DecodeString(fields["TradeType"])
		if err != nil || len(typ) != 1 {
			return bad()
		}
		if typ[0] == 0 {
			if !literal(v["native_trade_type"], "null") {
				return bad()
			}
		} else if value, present := v["native_trade_type"]; present && (literal(value, "null") || textField(v, "native_trade_type") != string(typ)) {
			return bad()
		}
		if typ[0] != '0' {
			if _, present := v["fill_id"]; present {
				return bad()
			}
			if row.Quality.State != "unresolved" || (!oneOf("unknown_trade_type", issues...) && !oneOf("unsupported_native_trade_type", issues...)) {
				return bad()
			}
		} else if row.Quality.State == "mapped" && !validID(textField(v, "fill_id")) {
			return bad()
		}
	}
	return nil
}

func factDoubleMatches(encoded, value string) bool {
	raw, err := hex.DecodeString(encoded)
	if err != nil || len(raw) != 8 {
		return false
	}
	v, err := strconv.ParseFloat(value, 64)
	return err == nil && !math.IsInf(v, 0) && !math.IsNaN(v) && math.Float64bits(v) == binary.LittleEndian.Uint64(raw)
}

func factCountMatches(encoded string, value json.RawMessage) bool {
	raw, err := hex.DecodeString(encoded)
	var count Count
	return err == nil && len(raw) == 4 && count.UnmarshalJSON(value) == nil && int64(int32(binary.LittleEndian.Uint32(raw))) == int64(count)
}
