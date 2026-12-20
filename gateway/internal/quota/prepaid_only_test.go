package quota

import (
	"context"
	"testing"
)

func TestPrepaidOnly_RequiresFundedWalletFromFirstRequest(t *testing.T) {
	tr := true
	e := syncTestEngine(&Definition{PrepaidOnly: &tr})

	block, overage, _ := e.Admit(context.Background(), "u1")
	if block == nil || overage {
		t.Fatalf("empty wallet on prepaid_only plan must block first request: block=%+v overage=%v", block, overage)
	}
	if block.Reason != "wallet_empty" {
		t.Fatalf("reason=%q, want wallet_empty", block.Reason)
	}

	e.SetOverageBalance("u1", 2.00)
	block, overage, release := e.Admit(context.Background(), "u1")
	if block != nil || !overage {
		t.Fatalf("funded wallet must admit in overage mode: block=%+v overage=%v", block, overage)
	}
	release()

	e.SetOverageBalance("u1", 0)
	block, overage, _ = e.Admit(context.Background(), "u1")
	if block == nil || overage || block.Reason != "wallet_empty" {
		t.Fatalf("drained wallet must re-block: block=%+v overage=%v", block, overage)
	}
}

func TestMerge_PrepaidOnlyOverride(t *testing.T) {
	tr, fa := true, false
	base := &Definition{PrepaidOnly: &tr}
	got := mergeDefs(base, &Definition{PrepaidOnly: &fa})
	if got.PrepaidOnly == nil || *got.PrepaidOnly {
		t.Fatalf("expected override to disable prepaid_only, got %+v", got.PrepaidOnly)
	}
}
