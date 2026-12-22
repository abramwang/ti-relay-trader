package ledger

import "encoding/json"

// BaselineWindow provides the same canonical bytes and scoped pagination as
// stored candidates, without turning a GET into a publication transaction.
type BaselineWindow struct {
	candidate CurrentBaselineCandidate
	digest    string
}

func PrepareBaselineWindow(c CurrentBaselineCandidate) (*BaselineWindow, error) {
	normalized, id, err := prepareCurrentBaseline(c)
	if err != nil {
		return nil, err
	}
	return &BaselineWindow{candidate: normalized, digest: id}, nil
}

func (v *BaselineWindow) Digest() string { return v.digest }

func (v *BaselineWindow) Summaries() map[string]CurrentBaselineResource {
	out := map[string]CurrentBaselineResource{}
	for k, rows := range v.candidate.Resources {
		out[k] = CurrentBaselineResource{TotalRows: len(rows), ContentSHA256: baselineHash(baselineRowsJSON(rows))}
	}
	return out
}

func (v *BaselineWindow) Page(m CurrentBaselineManifest, resource, cursor string, limit int) (CurrentBaselinePage, error) {
	var p CurrentBaselinePage
	offset, err := baselineOffset(m.BaselineID, resource, cursor, limit)
	rows, ok := v.candidate.Resources[resource]
	if err != nil || !ok || offset > 0 && offset >= len(rows) {
		return p, ErrCurrentBaselineInput
	}
	p.Items = []json.RawMessage{}
	for _, r := range rows[offset:min(len(rows), offset+limit)] {
		p.Items = append(p.Items, r.Document)
	}
	err = p.finish(m, resource, offset, len(rows))
	return p, err
}
