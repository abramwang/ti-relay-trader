package ledger

import (
	"context"
	"database/sql"
	"strconv"
	"time"
)

// Enumeration of retained local evidence, not proof of broker/Redis completeness.
type CurrentBaselineOutputInventory struct {
	Stream                 string `json:"stream"`
	Role                   string `json:"role"`
	ArchiveRows            int    `json:"archive_rows"`
	ReceiptObservations    *int   `json:"receipt_observations"`
	UnarchivedObservations *int   `json:"unarchived_observations"`
	ReceiptStatus          string `json:"receipt_status"`
	InitialCursor          string `json:"initial_cursor"`
	Cursor                 string `json:"cursor"`
	OtherRoute             bool   `json:"other_registered_route,omitempty"`
}

// No archive identity is invented for an observation whose application failed
// or omitted the legacy archive. Body remains bytes, including invalid UTF-8.
type CurrentBaselineUnarchivedOutput struct {
	Stream  string                          `json:"stream"`
	Role    string                          `json:"role"`
	EntryID string                          `json:"entry_id"`
	Body    []byte                          `json:"original_body_base64"`
	Receipt CurrentBaselineReceiptReference `json:"receipt"`
}

func readCurrentBaselineOutputInventory(ctx context.Context, tx *sql.Tx, src *CurrentBaselineSources, budget *int) error {
	// The existing receipt budget is shared across routes, not multiplied by
	// the number of historical registrations. Actual rows are checked below.
	totals := [2]int{}
	for _, r := range src.SourceHealth.Receipts {
		if !src.SourceHealth.ReceiptTrackingAvailable || !r.Found || !r.BindingMatched || r.Role == "hb" {
			continue
		}
		for i, count := range []*string{r.BatchCount, r.EntryCount} {
			if count == nil {
				return ErrCurrentBaselineCorrupt
			}
			n, err := strconv.Atoi(*count)
			if err != nil || n < 0 {
				return ErrCurrentBaselineCorrupt
			}
			if n > currentBaselineMaxRows-totals[i] {
				return ErrCurrentBaselineLimit
			}
			totals[i] += n
		}
	}
	known := map[string]int{}
	for i, r := range src.TradeCommands.Outputs {
		known[r.Archive.ArchiveID] = i
	}
	queryArchives := map[string]bool{}
	for _, q := range src.Queries {
		for _, r := range q.Replies {
			queryArchives[r.ArchiveID] = true
		}
	}
	src.TradeCommands.UnarchivedOutputs = []CurrentBaselineUnarchivedOutput{}
	streams := []CurrentBaselineOutputInventory{}
	for _, role := range []string{"reply", "event", "dlq"} {
		streams = append(streams, CurrentBaselineOutputInventory{Stream: currentBaselineStreamPrefix(src.Scope) + ":" + role, Role: role, ReceiptStatus: "unavailable"})
	}
	for _, r := range src.SourceHealth.Receipts {
		if r.OtherRoute && (r.Role == "reply" || r.Role == "event" || r.Role == "dlq") {
			streams = append(streams, CurrentBaselineOutputInventory{Stream: r.Stream, Role: r.Role, ReceiptStatus: "unavailable", OtherRoute: true})
		}
	}
	for _, inv := range streams {
		// Physical stream selection deliberately ignores account, role, origin and
		// body indexes. Misclassification must remain visible, not disappear.
		rows, err := tx.QueryContext(ctx, `SELECT raw_message_pk::text,stream_key,stream_id,direction,stream_role,
COALESCE(body_text,''),COALESCE(parse_error,''),received_at,COALESCE(origin_message_id,''),COALESCE(account_id,'')
FROM raw_stream_messages WHERE stream_key=$1 ORDER BY raw_stream_messages.raw_message_pk LIMIT $2`, inv.Stream, currentBaselineMaxRows+1)
		if err != nil {
			return err
		}
		archived := map[string]bool{}
		for rows.Next() {
			var item CurrentBaselineCommandOutput
			var account string
			r := &item.Archive
			if err = rows.Scan(&r.ArchiveID, &r.Stream, &r.EntryID, &r.Direction, &r.Role, &r.Body, &r.ParseError, &r.ReceivedAt, &item.IndexedOriginMessageID, &account); err != nil {
				rows.Close()
				return err
			}
			inv.ArchiveRows++
			*budget += len(r.Body)
			if inv.ArchiveRows > currentBaselineMaxRows || *budget > currentBaselineMaxBytes {
				rows.Close()
				return ErrCurrentBaselineLimit
			}
			archived[r.EntryID] = true
			if account != src.Scope.AccountID || r.Role != inv.Role || r.Direction != "out" {
				src.SourceHealth.reason("physical_output_archive_scope_mismatch")
			}
			item.IndexedAccountID = &account
			if i, ok := known[r.ArchiveID]; ok {
				src.TradeCommands.Outputs[i].IndexedAccountID = item.IndexedAccountID
			} else if !queryArchives[r.ArchiveID] {
				known[r.ArchiveID] = len(src.TradeCommands.Outputs)
				src.TradeCommands.Outputs = append(src.TradeCommands.Outputs, item)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(src.TradeCommands.Outputs) > currentBaselineMaxRows {
			return ErrCurrentBaselineLimit
		}
		if err = readUnarchivedBaselineOutputs(ctx, tx, src, &inv, archived, budget); err != nil {
			return err
		}
		src.SourceHealth.OutputInventory = append(src.SourceHealth.OutputInventory, inv)
	}
	return nil
}

func readUnarchivedBaselineOutputs(ctx context.Context, tx *sql.Tx, src *CurrentBaselineSources, inv *CurrentBaselineOutputInventory, archived map[string]bool, budget *int) error {
	receiver := baselineReceiptForStream(src.SourceHealth, inv.Stream, inv.Role)
	if receiver == nil {
		return nil
	}
	inv.InitialCursor, inv.Cursor = receiver.InitialCursor, receiver.Cursor
	if !src.SourceHealth.ReceiptTrackingAvailable {
		inv.ReceiptStatus = "protection_unavailable"
		return nil
	}
	if !receiver.BindingMatched || receiver.Stream != inv.Stream {
		inv.ReceiptStatus = "binding_mismatch"
		return nil
	}
	if receiver.BatchCount == nil || receiver.EntryCount == nil {
		return ErrCurrentBaselineCorrupt
	}
	if _, err := CompareCurrentBaselineStreamIDs(receiver.InitialCursor, "0-0"); err != nil {
		return ErrCurrentBaselineCorrupt
	}
	if cmp, err := CompareCurrentBaselineStreamIDs(receiver.Cursor, receiver.InitialCursor); err != nil || cmp < 0 {
		return ErrCurrentBaselineCorrupt
	}
	batches, err := strconv.Atoi(*receiver.BatchCount)
	if err != nil || batches < 0 {
		return ErrCurrentBaselineCorrupt
	}
	entries, err := strconv.Atoi(*receiver.EntryCount)
	if err != nil || entries < 0 {
		return ErrCurrentBaselineCorrupt
	}
	if batches > currentBaselineMaxRows || entries > currentBaselineMaxRows {
		return ErrCurrentBaselineLimit
	}
	rows, err := tx.QueryContext(ctx, `SELECT attempt_id,batch_sequence,received_at FROM ledger_stream_read_batches
WHERE stream_key=$1 ORDER BY batch_sequence LIMIT $2`, inv.Stream, currentBaselineMaxRows+2)
	if err != nil {
		return err
	}
	type batch struct {
		attempt  string
		sequence int
		at       time.Time
	}
	list := []batch{}
	for rows.Next() {
		var b batch
		if err = rows.Scan(&b.attempt, &b.sequence, &b.at); err != nil {
			rows.Close()
			return err
		}
		if b.sequence != len(list) || b.at.IsZero() || b.at.After(src.ReadAt) {
			rows.Close()
			return ErrCurrentBaselineCorrupt
		}
		list = append(list, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(list) != batches+1 || list[0].attempt != "bootstrap-v1" {
		return ErrCurrentBaselineCorrupt
	}
	cursor := receiver.InitialCursor
	observations, unarchived := 0, 0
	for _, b := range list {
		r, err := readLedgerReceipt(ctx, tx, inv.Stream, b.attempt)
		if err != nil {
			return err
		}
		if err = validateBaselineReceiptBatch(r); err != nil {
			return err
		}
		if r.StartCursor != cursor {
			return ErrCurrentBaselineCorrupt
		}
		if b.sequence == 0 && (len(r.Entries) != 0 || r.Outcome != "applied") {
			return ErrCurrentBaselineCorrupt
		}
		cursor = r.EndCursor
		*budget += len(r.Evidence) + len(r.ApplicationReport)
		for ordinal, e := range r.Entries {
			observations++
			*budget += len(e.Body)
			if *budget > currentBaselineMaxBytes {
				return ErrCurrentBaselineLimit
			}
			if archived[e.EntryID] {
				continue
			}
			unarchived++
			ref := CurrentBaselineReceiptReference{AttemptID: b.attempt, BatchSequence: strconv.Itoa(b.sequence), Ordinal: ordinal,
				BodySHA256: baselineHash(e.Body), BodyBytes: len(e.Body), Outcome: r.Outcome, ErrorCode: r.ErrorCode,
				StartCursor: r.StartCursor, EndCursor: r.EndCursor, EvidenceSHA256: baselineHash(r.Evidence),
				ApplicationReportSHA256: baselineHash(r.ApplicationReport), ReceivedAt: b.at}
			src.TradeCommands.UnarchivedOutputs = append(src.TradeCommands.UnarchivedOutputs, CurrentBaselineUnarchivedOutput{Stream: inv.Stream, Role: inv.Role, EntryID: e.EntryID, Body: e.Body, Receipt: ref})
			if len(src.TradeCommands.UnarchivedOutputs) > currentBaselineMaxRows {
				return ErrCurrentBaselineLimit
			}
		}
		if *budget > currentBaselineMaxBytes {
			return ErrCurrentBaselineLimit
		}
	}
	if observations != entries || cursor != receiver.Cursor {
		return ErrCurrentBaselineCorrupt
	}
	inv.ReceiptObservations, inv.UnarchivedObservations = &observations, &unarchived
	inv.ReceiptStatus = "retained_enumerated"
	return nil
}
