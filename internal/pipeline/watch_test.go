package pipeline

import (
	"context"
	"testing"
	"time"
)

func TestWatchWritesItsStatus(t *testing.T) {
	e := newEnv(t, `, "watch": {"graceSeconds": 0}`)
	if err := e.eng.Watch(context.Background(), WatchOptions{Once: true}); err != nil {
		t.Fatal(err)
	}
	st, ok, err := e.eng.Store.LoadWatch()
	if err != nil || !ok {
		t.Fatalf("watch status: ok=%v err=%v", ok, err)
	}
	if st.LastScan.IsZero() || st.StoppedAt.IsZero() || st.Running(time.Now()) {
		t.Fatalf("status %+v", st)
	}
	if len(st.Candidates) != 1 || st.Candidates[0].Number != 1 || st.Candidates[0].Action != "reported" {
		t.Fatalf("candidates %+v", st.Candidates)
	}
}
