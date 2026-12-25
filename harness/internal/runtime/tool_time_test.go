package runtime

import (
	"context"
	"testing"
	"time"
)

func TestToolTime_ThePersonsMinutesDoNotCount(t *testing.T) {
	ctx, cancel := WithToolTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	AskPerson(ctx, func(waiting context.Context) {
		<-ctx.Done()
		if waiting.Err() != nil {
			t.Fatal("the wait for the person was cut by the tool's time limit")
		}
	})
	next, stop := AfterPerson(ctx)
	defer stop()
	if next.Err() != nil {
		t.Fatal("the tool has no time left to go on with the answer")
	}
	if outOfTime(ctx) {
		t.Fatal("a call that waited for a person counts as too slow")
	}
}

func TestToolTime_ASlowToolIsStillCut(t *testing.T) {
	ctx, cancel := WithToolTimeout(t.Context(), time.Millisecond)
	defer cancel()
	<-ctx.Done()
	if !outOfTime(ctx) {
		t.Fatal("a tool that used up its time was not reported")
	}
}
