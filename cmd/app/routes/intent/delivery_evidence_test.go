package intent

import (
	"context"
	"errors"
	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	"testing"
)

type auditDeliveryReader struct {
	intent.DecisionReader
	intent.LiveDecisionReader
}
type evidenceLedger struct {
	owns bool
	err  error
	rows []outbound.Record
}

func (l evidenceLedger) OwnsJob(context.Context, int64, int64) (bool, error) { return l.owns, nil }
func (l evidenceLedger) ListByJob(context.Context, int64) ([]outbound.Record, error) {
	return l.rows, l.err
}
func (l evidenceLedger) RunOutcome(context.Context, int64) (string, string, int, error) {
	return "", "", 0, nil
}

func TestDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		ledger        svc.OutboundReader
		decisions     intent.DecisionReader
	}{
		{"empty", "no_output", evidenceLedger{owns: true}, nil},
		{"reader missing", "unavailable", nil, nil},
		{"query failed", "query_failed", evidenceLedger{owns: true, err: errors.New("read failed")}, nil},
		{"not owned", "restricted", evidenceLedger{}, nil},
		{"not visible", "restricted", evidenceLedger{owns: true, rows: []outbound.Record{{Text: "hidden"}}}, auditDeliveryReader{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NewHandler(&svc.ServiceContext{Outbound: tc.ledger, Decisions: tc.decisions}).deliveryFor(context.Background(), 1, 2)
			if got.Outcome != tc.outcome || got.Items == nil || len(got.Items) != 0 || got.Reason != "" || got.Denied != 0 {
				t.Fatalf("unexpected projection: %+v", got)
			}
		})
	}
}
