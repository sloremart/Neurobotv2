//go:build integration

// ivr_recordings (migración 053) contra MySQL real. Correr con: make test-integration (requiere
// LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestIVRRecordingRepo_Lifecycle(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewIVRRecordingRepo(db)
	n := time.Now().UnixNano()
	callID := fmt.Sprintf("v3:itest-rec-%d", n)
	recID := fmt.Sprintf("rec-%d", n)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM ivr_recordings WHERE call_id = ?", callID) })

	recorded := time.Now().AddDate(0, 0, -40).Truncate(time.Second)
	if err := repo.Upsert(ctx, IVRRecording{CallID: callID, TelnyxRecordingID: recID, DurationMs: 45000, RecordedAt: recorded}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	// Un aviso repetido no duplica ni falla.
	if err := repo.Upsert(ctx, IVRRecording{CallID: callID, TelnyxRecordingID: recID, RecordedAt: recorded}); err != nil {
		t.Fatalf("upsert repetido: %v", err)
	}
	if got := findRow(t, repo.PendingDownloads, callID, 20); got == nil {
		t.Fatal("sin copia local está pendiente")
	}
	// Sin copia local, NO está para borrar en Telnyx aunque pasó el plazo.
	if got := findRowBefore(t, repo.DueTelnyxDelete, callID, time.Now()); got != nil {
		t.Fatal("sin copia local no se borra en Telnyx")
	}
	if err := repo.MarkAttempt(ctx, callID, "403"); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkDownloaded(ctx, callID, "/data/ivr-recordings/x.mp3", 1234); err != nil {
		t.Fatal(err)
	}
	if got := findRow(t, repo.PendingDownloads, callID, 20); got != nil {
		t.Fatal("ya descargada no está pendiente")
	}
	got := findRowBefore(t, repo.DueTelnyxDelete, callID, time.Now().AddDate(0, 0, -30))
	if got == nil || got.DownloadedAt == nil || got.Attempts != 1 || got.LocalPath == "" {
		t.Fatalf("lista para borrar en Telnyx: %+v", got)
	}
	if err := repo.MarkTelnyxDeleted(ctx, callID); err != nil {
		t.Fatal(err)
	}
	if got := findRowBefore(t, repo.DueLocalDelete, callID, time.Now().AddDate(0, 0, -30)); got == nil {
		t.Fatal("la copia local vence por fecha")
	}
	if err := repo.MarkLocalDeleted(ctx, callID); err != nil {
		t.Fatal(err)
	}
	row, err := repo.Get(ctx, callID)
	if err != nil || row == nil || row.TelnyxDeletedAt == nil || row.LocalDeletedAt == nil || row.Bytes != 1234 {
		t.Fatalf("Get: %+v %v", row, err)
	}
}

func findRow(t *testing.T, f func(context.Context, int) ([]IVRRecording, error), callID string, arg int) *IVRRecording {
	t.Helper()
	rows, err := f(context.Background(), arg)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].CallID == callID {
			return &rows[i]
		}
	}
	return nil
}

func findRowBefore(t *testing.T, f func(context.Context, time.Time) ([]IVRRecording, error), callID string, before time.Time) *IVRRecording {
	t.Helper()
	rows, err := f(context.Background(), before)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].CallID == callID {
			return &rows[i]
		}
	}
	return nil
}
