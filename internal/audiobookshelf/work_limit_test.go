package audiobookshelf

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

// Not parallel: captures the process-global log output.
func TestServiceSyncSkipsNewWorksAtCap(t *testing.T) {
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startMockSnapshotServer(t)

	work, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{
		Title: "Project Hail Mary", Authors: []string{"Andy Weir"}, ISBN: "9780593135204", Format: "hardcover", Owned: true,
	})
	if err != nil {
		t.Fatalf("seed work: %v", err)
	}
	fx.lib.SetMaxWorks(1)

	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t),
		FamilyID: "0123456789abcdef0123456789abcdef", AllowedURLsEnv: mock.srv.URL + "/abs/", Now: fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Stop)
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL+"/abs", "tok_v1"); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	_, err = svc.SyncUser(ctx, fx.alice.ID)
	if !errors.Is(err, library.ErrWorkLimit) {
		t.Fatalf("sync err = %v, want ErrWorkLimit", err)
	}
	st, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || st.LastError != "family work limit reached" {
		t.Fatalf("status = %+v err=%v", st, err)
	}
	assertSyncedHailMaryReading(t, fx.lib, fx.alice.ID, work.ID)
	assertWorkCount(t, fx.lib, fx.alice.ID, 1)

	want := "event=family_limit outcome=denied limit=works family_id=0123456789abcdef0123456789abcdef"
	if n := strings.Count(buf.String(), want); n != 1 {
		t.Fatalf("audit records = %d, want 1; log=%q", n, buf.String())
	}
	if strings.Contains(buf.String(), "Piranesi") || strings.Contains(buf.String(), mock.srv.URL) {
		t.Fatalf("log leaks data: %q", buf.String())
	}
}
