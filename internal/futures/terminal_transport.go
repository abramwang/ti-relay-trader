package futures

import (
	"context"
	"strings"
)

// A manifest remains the bootstrap. Follow only a matching registered route
// with a persisted run transition; this read never reconciles or grants ready.
func (r *TerminalReader) currentAccount(ctx context.Context, index int) (TerminalAccountConfig, error) {
	a := r.manifest.Accounts[index]
	info, err := r.sources[index].reader.client.Info(ctx, "server").Result()
	if err != nil {
		return a, err
	}
	if strings.Contains("\n"+info, "\nrun_id:"+a.ServerRunID+"\r\n") {
		return a, nil
	}
	if a.Execution == nil {
		return a, ErrStreamIdentity
	}
	target := TestQueryTarget{SourceID: a.SourceID, ServerRunID: a.ServerRunID, Epoch: a.Epoch, Group: a.Execution.CommandGroup}
	next, err := registeredCaptureTarget(ctx, r.db, a.Scope, target, "")
	if err != nil || !strings.Contains("\n"+info, "\nrun_id:"+next.ServerRunID+"\r\n") {
		return a, ErrStreamIdentity
	}
	a.ServerRunID = next.ServerRunID
	return a, nil
}
