package store

import (
	"context"
	"testing"
)

func TestStatsCountSyncedChatsSeparately(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	_ = s.UpsertChats(ctx, []Chat{{ID: 1, Kind: KindUser, Title: "A"}, {ID: 2, Kind: KindUser, Title: "B"}, {ID: 3, Kind: KindUser, Title: "C"}})
	_ = s.SetSelected(ctx, []int64{1, 2})
	_ = s.SetCursor(ctx, 1, 10)
	_ = s.SetCursor(ctx, 3, 10) // not selected: doesn't count
	st, err := s.Stats(ctx)
	if err != nil || st.SelectedChats != 2 || st.SyncedChats != 1 {
		t.Fatalf("selected and synced are different numbers: %+v %v", st, err)
	}
	_ = s.ResetCursors(ctx)
	if st, _ := s.Stats(ctx); st.SyncedChats != 0 {
		t.Fatalf("after a reset nothing is synced yet: %+v", st)
	}
}
