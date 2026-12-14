package session

import (
	"context"
	"fmt"
	"testing"
	"time"

	birdpkg "github.com/neuro-bot/neuro-bot/internal/bird"
)

// mockRepo is a test-local mock implementing SessionRepo.
type mockRepo struct {
	findActiveByPhoneFn  func(ctx context.Context, phone string) (*Session, error)
	findCurrentByPhoneFn func(ctx context.Context, phone string) (*Session, error)
	createFn             func(ctx context.Context, s *Session) error
	saveFn               func(ctx context.Context, s *Session) error
	updateStatusFn       func(ctx context.Context, sessionID, status string) error
	renewExpiryFn        func(ctx context.Context, sessionID string, expiresAt time.Time) error
	setContextFn         func(ctx context.Context, sessionID, key, value string) error
	setContextBatchFn    func(ctx context.Context, sessionID string, kvs map[string]string) error
	getContextFn         func(ctx context.Context, sessionID, key string) (string, error)
	getAllContextFn      func(ctx context.Context, sessionID string) (map[string]string, error)
	clearContextFn       func(ctx context.Context, sessionID string, keys ...string) error
	clearAllContextFn    func(ctx context.Context, sessionID string) error
	markEscalatedFn      func(ctx context.Context, sessionID, teamID string) error
	resumeSessionFn      func(ctx context.Context, sessionID, newState string, timeoutMinutes int) error
	findEscalatedFn      func(ctx context.Context) ([]EscalatedSession, error)
	findInactiveFn       func(ctx context.Context, idleMinutes int) ([]InactiveSession, error)
	touchPatientFn       func(ctx context.Context, sessionID string, expiresAt time.Time) error
	touchAgentFn         func(ctx context.Context, phone string) error
	incrementRemFn       func(ctx context.Context, sessionID string) error
	markAbandonedFn      func(ctx context.Context, sessionID string) error
	updateConvIDFn       func(ctx context.Context, phone, conversationID string) error
	setContactFn         func(ctx context.Context, sessionID, contact string) error
}

func (r *mockRepo) SetContactIdentifier(ctx context.Context, sessionID, contact string) error {
	if r.setContactFn != nil {
		return r.setContactFn(ctx, sessionID, contact)
	}
	return nil
}

func (r *mockRepo) FindActiveByPhone(ctx context.Context, phone string) (*Session, error) {
	if r.findActiveByPhoneFn != nil {
		return r.findActiveByPhoneFn(ctx, phone)
	}
	return nil, nil
}

func (r *mockRepo) FindCurrentByPhone(ctx context.Context, phone string) (*Session, error) {
	if r.findCurrentByPhoneFn != nil {
		return r.findCurrentByPhoneFn(ctx, phone)
	}
	return r.FindActiveByPhone(ctx, phone)
}

func (r *mockRepo) Create(ctx context.Context, s *Session) error {
	if r.createFn != nil {
		return r.createFn(ctx, s)
	}
	return nil
}

func (r *mockRepo) Save(ctx context.Context, s *Session) error {
	if r.saveFn != nil {
		return r.saveFn(ctx, s)
	}
	return nil
}

func (r *mockRepo) UpdateStatus(ctx context.Context, sessionID, status string) error {
	if r.updateStatusFn != nil {
		return r.updateStatusFn(ctx, sessionID, status)
	}
	return nil
}

func (r *mockRepo) RenewExpiry(ctx context.Context, sessionID string, expiresAt time.Time) error {
	if r.renewExpiryFn != nil {
		return r.renewExpiryFn(ctx, sessionID, expiresAt)
	}
	return nil
}

func (r *mockRepo) UpdateConversationIDByPhone(ctx context.Context, phone, conversationID string) error {
	if r.updateConvIDFn != nil {
		return r.updateConvIDFn(ctx, phone, conversationID)
	}
	return nil
}

func (r *mockRepo) FindInactiveSessions(ctx context.Context, idleMinutes int) ([]InactiveSession, error) {
	if r.findInactiveFn != nil {
		return r.findInactiveFn(ctx, idleMinutes)
	}
	return nil, nil
}

func (r *mockRepo) FindExpiredEscalatedSessions(ctx context.Context) ([]ExpiredEscalatedSession, error) {
	return nil, nil
}

func (r *mockRepo) MarkAbandoned(ctx context.Context, sessionID string) error {
	if r.markAbandonedFn != nil {
		return r.markAbandonedFn(ctx, sessionID)
	}
	return nil
}

func (r *mockRepo) FindEscalatedSessions(ctx context.Context) ([]EscalatedSession, error) {
	if r.findEscalatedFn != nil {
		return r.findEscalatedFn(ctx)
	}
	return nil, nil
}

func (r *mockRepo) TouchPatientActivity(ctx context.Context, sessionID string, expiresAt time.Time) error {
	if r.touchPatientFn != nil {
		return r.touchPatientFn(ctx, sessionID, expiresAt)
	}
	return nil
}

func (r *mockRepo) TouchAgentActivity(ctx context.Context, phone string) error {
	if r.touchAgentFn != nil {
		return r.touchAgentFn(ctx, phone)
	}
	return nil
}

func (r *mockRepo) IncrementAgentReminders(ctx context.Context, sessionID string) error {
	if r.incrementRemFn != nil {
		return r.incrementRemFn(ctx, sessionID)
	}
	return nil
}

func (r *mockRepo) SetContext(ctx context.Context, sessionID, key, value string) error {
	if r.setContextFn != nil {
		return r.setContextFn(ctx, sessionID, key, value)
	}
	return nil
}

func (r *mockRepo) SetContextBatch(ctx context.Context, sessionID string, kvs map[string]string) error {
	if r.setContextBatchFn != nil {
		return r.setContextBatchFn(ctx, sessionID, kvs)
	}
	return nil
}

func (r *mockRepo) GetContext(ctx context.Context, sessionID, key string) (string, error) {
	if r.getContextFn != nil {
		return r.getContextFn(ctx, sessionID, key)
	}
	return "", nil
}

func (r *mockRepo) GetAllContext(ctx context.Context, sessionID string) (map[string]string, error) {
	if r.getAllContextFn != nil {
		return r.getAllContextFn(ctx, sessionID)
	}
	return make(map[string]string), nil
}

func (r *mockRepo) ClearContext(ctx context.Context, sessionID string, keys ...string) error {
	if r.clearContextFn != nil {
		return r.clearContextFn(ctx, sessionID, keys...)
	}
	return nil
}

func (r *mockRepo) ClearAllContext(ctx context.Context, sessionID string) error {
	if r.clearAllContextFn != nil {
		return r.clearAllContextFn(ctx, sessionID)
	}
	return nil
}

func (r *mockRepo) MarkEscalated(ctx context.Context, sessionID, teamID string) error {
	if r.markEscalatedFn != nil {
		return r.markEscalatedFn(ctx, sessionID, teamID)
	}
	return nil
}

func (r *mockRepo) ResumeSession(ctx context.Context, sessionID, newState string, timeoutMinutes int) error {
	if r.resumeSessionFn != nil {
		return r.resumeSessionFn(ctx, sessionID, newState, timeoutMinutes)
	}
	return nil
}

func (r *mockRepo) CompleteActiveByPhone(ctx context.Context, phone string) error {
	return nil
}

func newTestSession() *Session {
	return &Session{
		ID:           "sess-1",
		PhoneNumber:  "+573001234567",
		CurrentState: "CHECK_BUSINESS_HOURS",
		Status:       StatusActive,
		Context:      make(map[string]string),
		CreatedAt:    time.Now(),
		ExpiresAt:    time.Now().Add(2 * time.Hour),
	}
}

func TestFindOrCreate_NewSession(t *testing.T) {
	repo := &mockRepo{}
	mgr := NewSessionManager(repo, 120)

	sess, isNew, err := mgr.FindOrCreate(context.Background(), "+573001234567")
	if err != nil {
		t.Fatal(err)
	}
	if !isNew {
		t.Error("expected isNew=true")
	}
	if sess.PhoneNumber != "+573001234567" {
		t.Errorf("expected phone, got %s", sess.PhoneNumber)
	}
	if sess.CurrentState != "CHECK_BUSINESS_HOURS" {
		t.Errorf("expected CHECK_BUSINESS_HOURS, got %s", sess.CurrentState)
	}
}

func TestFindOrCreate_ExistingSession(t *testing.T) {
	existing := newTestSession()
	existing.ID = "existing-id"
	repo := &mockRepo{
		findActiveByPhoneFn: func(ctx context.Context, phone string) (*Session, error) {
			return existing, nil
		},
	}
	mgr := NewSessionManager(repo, 120)

	sess, isNew, err := mgr.FindOrCreate(context.Background(), "+573001234567")
	if err != nil {
		t.Fatal(err)
	}
	if isNew {
		t.Error("expected isNew=false")
	}
	if sess.ID != "existing-id" {
		t.Errorf("expected existing-id, got %s", sess.ID)
	}
}

func TestFindOrCreate_Error(t *testing.T) {
	repo := &mockRepo{
		findActiveByPhoneFn: func(ctx context.Context, phone string) (*Session, error) {
			return nil, fmt.Errorf("db error")
		},
	}
	mgr := NewSessionManager(repo, 120)

	_, _, err := mgr.FindOrCreate(context.Background(), "+573001234567")
	if err == nil {
		t.Error("expected error")
	}
}

func TestRenewTimeout(t *testing.T) {
	renewed := false
	repo := &mockRepo{
		renewExpiryFn: func(ctx context.Context, sessionID string, expiresAt time.Time) error {
			renewed = true
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()
	// Expiry corto a propósito: newTestSession usa Now+2h (== timeout) y en Windows dos time.Now()
	// consecutivos caen en el mismo tick del reloj → After() sobre iguales fallaba (flake).
	sess.ExpiresAt = time.Now().Add(30 * time.Minute)
	oldExpiry := sess.ExpiresAt

	err := mgr.RenewTimeout(context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	if !renewed {
		t.Error("expected repo.RenewExpiry to be called")
	}
	if !sess.ExpiresAt.After(oldExpiry) {
		t.Error("expected ExpiresAt to be extended")
	}
}

func TestSaveState_WithContext(t *testing.T) {
	savedState := ""
	batchCalled := false
	repo := &mockRepo{
		saveFn: func(ctx context.Context, s *Session) error {
			savedState = s.CurrentState
			return nil
		},
		setContextBatchFn: func(ctx context.Context, sessionID string, kvs map[string]string) error {
			batchCalled = true
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.SaveState(context.Background(), sess, "MAIN_MENU",
		map[string]string{"key1": "val1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if savedState != "MAIN_MENU" {
		t.Errorf("expected MAIN_MENU, got %s", savedState)
	}
	if !batchCalled {
		t.Error("expected SetContextBatch to be called")
	}
	if sess.Context["key1"] != "val1" {
		t.Error("expected in-memory context update")
	}
}

func TestSaveState_WithClearCtx(t *testing.T) {
	clearCalled := false
	repo := &mockRepo{
		clearContextFn: func(ctx context.Context, sessionID string, keys ...string) error {
			clearCalled = true
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()
	sess.Context["old_key"] = "old_val"

	err := mgr.SaveState(context.Background(), sess, "NEXT", nil, []string{"old_key"})
	if err != nil {
		t.Fatal(err)
	}
	if !clearCalled {
		t.Error("expected ClearContext to be called")
	}
	if _, exists := sess.Context["old_key"]; exists {
		t.Error("expected old_key to be deleted from memory")
	}
}

func TestSetContext(t *testing.T) {
	repo := &mockRepo{}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.SetContext(context.Background(), sess, "foo", "bar")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Context["foo"] != "bar" {
		t.Error("expected in-memory update")
	}
}

func TestSetContextBatch(t *testing.T) {
	repo := &mockRepo{}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.SetContextBatch(context.Background(), sess, map[string]string{"a": "1", "b": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Context["a"] != "1" || sess.Context["b"] != "2" {
		t.Error("expected batch update in memory")
	}
}

func TestClearAllContext(t *testing.T) {
	repo := &mockRepo{}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()
	sess.Context["x"] = "y"

	err := mgr.ClearAllContext(context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.Context) != 0 {
		t.Error("expected empty context after ClearAll")
	}
}

// Reiniciar la conversación (menú) olvida también al paciente identificado: si no, el siguiente
// paciente de la misma conversación heredaba su nombre y documento en el resumen del asesor (N12).
func TestClearAllContext_ForgetsThePatient(t *testing.T) {
	mgr := NewSessionManager(&mockRepo{}, 120)
	sess := newTestSession()
	sess.PatientID, sess.PatientDoc, sess.PatientName = "77", "9990000101", "FICTICIA PRUEBAUNO"
	sess.PatientAge, sess.PatientGender, sess.PatientEntity, sess.MenuOption = 31, "F", "EPS002", "agendar"
	if err := mgr.ClearAllContext(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	if sess.PatientID != "" || sess.PatientDoc != "" || sess.PatientName != "" || sess.PatientAge != 0 ||
		sess.PatientGender != "" || sess.PatientEntity != "" || sess.MenuOption != "" {
		t.Errorf("el paciente sobrevive al reinicio: %+v", sess)
	}
}

func TestComplete(t *testing.T) {
	statusSaved := ""
	repo := &mockRepo{
		updateStatusFn: func(ctx context.Context, sessionID, status string) error {
			statusSaved = status
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.Complete(context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != StatusCompleted {
		t.Errorf("expected completed, got %s", sess.Status)
	}
	if statusSaved != StatusCompleted {
		t.Errorf("expected repo to receive completed, got %s", statusSaved)
	}
}

func TestEscalate(t *testing.T) {
	repo := &mockRepo{}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.Escalate(context.Background(), sess, "team-test")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != StatusEscalated {
		t.Errorf("expected escalated, got %s", sess.Status)
	}
	if sess.EscalatedTeam != "team-test" {
		t.Errorf("expected team-test, got %s", sess.EscalatedTeam)
	}
	if sess.EscalatedAt == nil {
		t.Error("expected EscalatedAt to be set")
	}
}

func TestFindOrCreate_GetAllContextError(t *testing.T) {
	existing := newTestSession()
	existing.ID = "existing-id"
	repo := &mockRepo{
		findActiveByPhoneFn: func(ctx context.Context, phone string) (*Session, error) {
			return existing, nil
		},
		getAllContextFn: func(ctx context.Context, sessionID string) (map[string]string, error) {
			return nil, fmt.Errorf("ctx load error")
		},
	}
	mgr := NewSessionManager(repo, 120)

	_, _, err := mgr.FindOrCreate(context.Background(), "+573001234567")
	if err == nil {
		t.Fatal("expected error when GetAllContext fails")
	}
	if err.Error() != "ctx load error" {
		t.Errorf("expected 'ctx load error', got %q", err.Error())
	}
}

func TestFindOrCreate_CreateError(t *testing.T) {
	repo := &mockRepo{
		findActiveByPhoneFn: func(ctx context.Context, phone string) (*Session, error) {
			return nil, nil // no existing session
		},
		createFn: func(ctx context.Context, s *Session) error {
			return fmt.Errorf("create failed")
		},
	}
	mgr := NewSessionManager(repo, 120)

	_, _, err := mgr.FindOrCreate(context.Background(), "+573001234567")
	if err == nil {
		t.Fatal("expected error when Create fails")
	}
	if err.Error() != "create failed" {
		t.Errorf("expected 'create failed', got %q", err.Error())
	}
}

func TestSaveState_SaveError(t *testing.T) {
	repo := &mockRepo{
		saveFn: func(ctx context.Context, s *Session) error {
			return fmt.Errorf("save failed")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.SaveState(context.Background(), sess, "NEXT", nil, nil)
	if err == nil {
		t.Fatal("expected error when Save fails")
	}
	if err.Error() != "save failed" {
		t.Errorf("expected 'save failed', got %q", err.Error())
	}
}

func TestSaveState_SetContextBatchError(t *testing.T) {
	repo := &mockRepo{
		saveFn: func(ctx context.Context, s *Session) error {
			return nil // Save succeeds
		},
		setContextBatchFn: func(ctx context.Context, sessionID string, kvs map[string]string) error {
			return fmt.Errorf("batch failed")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.SaveState(context.Background(), sess, "NEXT",
		map[string]string{"key": "val"}, nil)
	if err == nil {
		t.Fatal("expected error when SetContextBatch fails")
	}
	if err.Error() != "batch failed" {
		t.Errorf("expected 'batch failed', got %q", err.Error())
	}
}

func TestSaveState_ClearContextError(t *testing.T) {
	repo := &mockRepo{
		saveFn: func(ctx context.Context, s *Session) error {
			return nil
		},
		clearContextFn: func(ctx context.Context, sessionID string, keys ...string) error {
			return fmt.Errorf("clear failed")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()
	sess.Context["old"] = "val"

	err := mgr.SaveState(context.Background(), sess, "NEXT", nil, []string{"old"})
	if err == nil {
		t.Fatal("expected error when ClearContext fails")
	}
	if err.Error() != "clear failed" {
		t.Errorf("expected 'clear failed', got %q", err.Error())
	}
}

func TestSaveState_BothUpdateAndClear(t *testing.T) {
	batchCalled := false
	clearCalled := false
	repo := &mockRepo{
		saveFn: func(ctx context.Context, s *Session) error {
			return nil
		},
		setContextBatchFn: func(ctx context.Context, sessionID string, kvs map[string]string) error {
			batchCalled = true
			if kvs["new_key"] != "new_val" {
				return fmt.Errorf("unexpected batch kvs: %v", kvs)
			}
			return nil
		},
		clearContextFn: func(ctx context.Context, sessionID string, keys ...string) error {
			clearCalled = true
			if len(keys) != 1 || keys[0] != "old_key" {
				return fmt.Errorf("unexpected clear keys: %v", keys)
			}
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()
	sess.Context["old_key"] = "old_val"

	err := mgr.SaveState(context.Background(), sess, "NEXT",
		map[string]string{"new_key": "new_val"}, []string{"old_key"})
	if err != nil {
		t.Fatal(err)
	}
	if !batchCalled {
		t.Error("expected SetContextBatch to be called")
	}
	if !clearCalled {
		t.Error("expected ClearContext to be called")
	}
	if sess.Context["new_key"] != "new_val" {
		t.Error("expected new_key in memory")
	}
	if _, exists := sess.Context["old_key"]; exists {
		t.Error("expected old_key to be deleted from memory")
	}
}

func TestSaveState_EmptyMaps(t *testing.T) {
	batchCalled := false
	clearCalled := false
	repo := &mockRepo{
		saveFn: func(ctx context.Context, s *Session) error {
			return nil
		},
		setContextBatchFn: func(ctx context.Context, sessionID string, kvs map[string]string) error {
			batchCalled = true
			return nil
		},
		clearContextFn: func(ctx context.Context, sessionID string, keys ...string) error {
			clearCalled = true
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	// Pass empty maps — neither batch nor clear should be called
	err := mgr.SaveState(context.Background(), sess, "NEXT",
		map[string]string{}, []string{})
	if err != nil {
		t.Fatal(err)
	}
	if batchCalled {
		t.Error("SetContextBatch should NOT be called for empty updateCtx")
	}
	if clearCalled {
		t.Error("ClearContext should NOT be called for empty clearCtx")
	}
}

func TestSetContext_RepoError(t *testing.T) {
	repo := &mockRepo{
		setContextFn: func(ctx context.Context, sessionID, key, value string) error {
			return fmt.Errorf("set ctx error")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.SetContext(context.Background(), sess, "foo", "bar")
	if err == nil {
		t.Fatal("expected error when SetContext repo fails")
	}
	// Memory should NOT be updated when repo fails
	if sess.Context["foo"] == "bar" {
		t.Error("expected in-memory context NOT to be updated on repo error")
	}
}

func TestSetContextBatch_RepoError(t *testing.T) {
	repo := &mockRepo{
		setContextBatchFn: func(ctx context.Context, sessionID string, kvs map[string]string) error {
			return fmt.Errorf("batch error")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.SetContextBatch(context.Background(), sess,
		map[string]string{"a": "1", "b": "2"})
	if err == nil {
		t.Fatal("expected error when SetContextBatch repo fails")
	}
	// Memory should NOT be updated
	if sess.Context["a"] == "1" {
		t.Error("expected in-memory context NOT to be updated on repo error")
	}
}

func TestClearAllContext_RepoError(t *testing.T) {
	repo := &mockRepo{
		clearAllContextFn: func(ctx context.Context, sessionID string) error {
			return fmt.Errorf("clear all error")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()
	sess.Context["x"] = "y"

	err := mgr.ClearAllContext(context.Background(), sess)
	if err == nil {
		t.Fatal("expected error when ClearAllContext repo fails")
	}
	// Memory should NOT be cleared on error
	if len(sess.Context) == 0 {
		t.Error("expected context NOT to be cleared on repo error")
	}
}

func TestComplete_RepoError(t *testing.T) {
	repo := &mockRepo{
		updateStatusFn: func(ctx context.Context, sessionID, status string) error {
			return fmt.Errorf("update status error")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.Complete(context.Background(), sess)
	if err == nil {
		t.Fatal("expected error when UpdateStatus fails")
	}
	// Note: status is already set in memory before repo call
	if sess.Status != StatusCompleted {
		t.Errorf("expected status set in memory even on error, got %s", sess.Status)
	}
}

func TestEscalate_RepoError(t *testing.T) {
	repo := &mockRepo{
		markEscalatedFn: func(ctx context.Context, sessionID, teamID string) error {
			return fmt.Errorf("mark escalated error")
		},
	}
	mgr := NewSessionManager(repo, 120)
	sess := newTestSession()

	err := mgr.Escalate(context.Background(), sess, "team-test")
	if err == nil {
		t.Fatal("expected error when MarkEscalated fails")
	}
	// Status is already set in memory before repo call
	if sess.Status != StatusEscalated {
		t.Errorf("expected status set in memory even on error, got %s", sess.Status)
	}
}

// TestUpdateConversationID_TargetedUpdate (H2): UpdateConversationID debe hacer un UPDATE dirigido
// de la columna y NUNCA FindActiveByPhone + Save (que reescribe la fila completa → lost update).
func TestUpdateConversationID_TargetedUpdate(t *testing.T) {
	got := ""
	repo := &mockRepo{
		updateConvIDFn: func(_ context.Context, phone, convID string) error {
			got = phone + "|" + convID
			return nil
		},
		findActiveByPhoneFn: func(_ context.Context, _ string) (*Session, error) {
			t.Error("UpdateConversationID must NOT call FindActiveByPhone (lost-update path)")
			return nil, nil
		},
		saveFn: func(_ context.Context, _ *Session) error {
			t.Error("UpdateConversationID must NOT call Save (full-row write = lost update)")
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	if err := mgr.UpdateConversationID(context.Background(), "+573001234567", "conv-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "+573001234567|conv-1" {
		t.Errorf("expected targeted update with phone+conv, got %q", got)
	}
}

func TestUpdateConversationID_NoopOnEmpty(t *testing.T) {
	repo := &mockRepo{
		updateConvIDFn: func(_ context.Context, _, _ string) error {
			t.Error("must not update on empty phone/conversationID")
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	_ = mgr.UpdateConversationID(context.Background(), "", "conv")
	_ = mgr.UpdateConversationID(context.Background(), "+573001234567", "")
}

func TestPhoneMutex_Returns(t *testing.T) {
	repo := &mockRepo{}
	mgr := NewSessionManager(repo, 120)

	pm := mgr.PhoneMutex()
	if pm == nil {
		t.Fatal("expected non-nil PhoneMutex")
	}
}

// mockInactivityBird records calls for the escalated-session checker tests.
type mockInactivityBird struct {
	internalTexts   []string
	sentTexts       []string // textos al PACIENTE (SendText) — para asertar recordatorios
	closedFeeds     int
	internalSendErr error // si != nil, SendInternalText lo devuelve (no agrega a internalTexts)
}

func (m *mockInactivityBird) SendText(_, _, text string) (string, error) {
	m.sentTexts = append(m.sentTexts, text)
	return "", nil
}

func (m *mockInactivityBird) SendInternalText(_, _, text string) (string, error) {
	if m.internalSendErr != nil {
		return "", m.internalSendErr
	}
	m.internalTexts = append(m.internalTexts, text)
	return "msg-id", nil
}

func (m *mockInactivityBird) UnassignFeedItem(_, _ string, _ bool) error { return nil }

func (m *mockInactivityBird) CloseFeedItems(_, _ string) error {
	m.closedFeeds++
	return nil
}

// nectarCloseMinForTest es el umbral de cierre por silencio de las sesiones de Néctar en las pruebas.
const nectarCloseMinForTest = 480

func escalationDeps(bird *mockInactivityBird) InactivityDeps {
	return InactivityDeps{
		BirdClient:               bird,
		EscalationCloseMin:       120,
		NectarEscalationCloseMin: nectarCloseMinForTest,
		AgentReminderMin:         15,
		AgentReminderMax:         3,
	}
}

// TestCheckEscalatedSessions_CloseOnPatientSilence: el paciente lleva > CloseMin en silencio → cerrar.
func TestCheckEscalatedSessions_CloseOnPatientSilence(t *testing.T) {
	abandoned := ""
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-130 * time.Minute), // > 120
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, sessionID string) error { abandoned = sessionID; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	bird := &mockInactivityBird{}

	mgr.checkEscalatedSessions(context.Background(), escalationDeps(bird))

	if abandoned != "s1" {
		t.Errorf("expected session s1 abandoned, got %q", abandoned)
	}
	if bird.closedFeeds != 1 {
		t.Errorf("expected 1 feed closed, got %d", bird.closedFeeds)
	}
	if len(bird.internalTexts) != 0 {
		t.Errorf("expected no agent reminder when closing, got %d", len(bird.internalTexts))
	}
}

// TestCheckEscalatedSessions_RemindWhenAgentSilent: paciente espera, agente no respondió → recordatorio.
func TestCheckEscalatedSessions_RemindWhenAgentSilent(t *testing.T) {
	incremented := ""
	abandoned := false
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-16 * time.Minute), // > 15, < 120
				LastAgentMsg:   nil,
				RemindersSent:  0,
			}}, nil
		},
		incrementRemFn:  func(_ context.Context, sessionID string) error { incremented = sessionID; return nil },
		markAbandonedFn: func(_ context.Context, _ string) error { abandoned = true; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	bird := &mockInactivityBird{}

	mgr.checkEscalatedSessions(context.Background(), escalationDeps(bird))

	if abandoned {
		t.Error("session must not be closed while patient is recent")
	}
	if len(bird.internalTexts) != 1 {
		t.Fatalf("expected 1 agent reminder, got %d", len(bird.internalTexts))
	}
	if incremented != "s1" {
		t.Errorf("expected reminder counter incremented for s1, got %q", incremented)
	}
}

// TestCheckEscalatedSessions_NoRemindWhenAgentReplied: el agente respondió tras el último msg del paciente.
func TestCheckEscalatedSessions_NoRemindWhenAgentReplied(t *testing.T) {
	now := time.Now()
	agentReply := now.Add(-1 * time.Minute)
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: now.Add(-16 * time.Minute),
				LastAgentMsg:   &agentReply, // posterior al paciente → atendido
			}}, nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	bird := &mockInactivityBird{}

	mgr.checkEscalatedSessions(context.Background(), escalationDeps(bird))

	if len(bird.internalTexts) != 0 {
		t.Errorf("expected no reminder when agent already replied, got %d", len(bird.internalTexts))
	}
}

// TestCheckEscalatedSessions_StopsAtMax: no recordar más allá de AgentReminderMax.
func TestCheckEscalatedSessions_StopsAtMax(t *testing.T) {
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-90 * time.Minute),
				RemindersSent:  3, // == max
			}}, nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	bird := &mockInactivityBird{}

	mgr.checkEscalatedSessions(context.Background(), escalationDeps(bird))

	if len(bird.internalTexts) != 0 {
		t.Errorf("expected no reminder past max, got %d", len(bird.internalTexts))
	}
}

// TestCheckEscalatedSessions_ClosesOnInactiveConversation (BUG-005): si el recordatorio al agente
// falla porque la conversación de Bird ya no está activa (el agente la cerró), la escalación se cierra
// en vez de reintentar cada minuto indefinidamente.
func TestCheckEscalatedSessions_ClosesOnInactiveConversation(t *testing.T) {
	var abandoned string
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-90 * time.Minute), // ya vencido el recordatorio
				RemindersSent:  0,
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, sessionID string) error { abandoned = sessionID; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	bird := &mockInactivityBird{internalSendErr: fmt.Errorf("send: %w", birdpkg.ErrConversationNotActive)}

	deps := escalationDeps(bird)
	deps.EscalationCloseMin = 0 // aislar: que NO cierre por silencio, solo por conversación inactiva
	mgr.checkEscalatedSessions(context.Background(), deps)

	if abandoned != "s1" {
		t.Errorf("esperaba que la sesión s1 se cerrara (MarkAbandoned), got %q", abandoned)
	}
	if rec.expire != 1 {
		t.Errorf("esperaba 1 Expire de la escalación, got %d", rec.expire)
	}
	if len(bird.internalTexts) != 0 {
		t.Errorf("no debió registrarse recordatorio enviado, got %d", len(bird.internalTexts))
	}
}

func TestStartInactivityChecker_ContextCancellation(t *testing.T) {
	repo := &mockRepo{}
	mgr := NewSessionManager(repo, 120)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		mgr.StartInactivityChecker(ctx, InactivityDeps{
			ReminderMin: 5,
			CloseMin:    15,
		})
		close(done)
	}()

	// Cancel immediately
	cancel()

	// Wait for goroutine to exit
	select {
	case <-done:
		// goroutine exited — success
	case <-time.After(2 * time.Second):
		t.Fatal("StartInactivityChecker goroutine did not exit after context cancellation")
	}
}

// --- Escalation recorder wiring (tabla escalations) ---

type mockEscalationRecorder struct {
	touch, resume, closeN, expire, noShow int
	resolution                            []string
}

func (m *mockEscalationRecorder) TouchAgent(_ context.Context, _ string) error { m.touch++; return nil }

func (m *mockEscalationRecorder) Resume(_ context.Context, _ string) error { m.resume++; return nil }

func (m *mockEscalationRecorder) Close(_ context.Context, _ string) error { m.closeN++; return nil }

func (m *mockEscalationRecorder) Expire(_ context.Context, _ string) error { m.expire++; return nil }

func (m *mockEscalationRecorder) NoShow(_ context.Context, _ string) error { m.noShow++; return nil }

func (m *mockEscalationRecorder) SetResolution(_ context.Context, phone, resolvedBy, escalatedBy string) error {
	m.resolution = append(m.resolution, phone+"|"+resolvedBy+"|"+escalatedBy)
	return nil
}

// SetResolution delega en el registro de escalaciones con el teléfono de la sesión; sin registro
// no hace nada.
func TestSetResolution_DelegatesToTheRecorder(t *testing.T) {
	mgr := NewSessionManager(&mockRepo{}, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	sess := &Session{ID: "s1", PhoneNumber: "nectar:5", Status: StatusEscalated}

	if err := mgr.SetResolution(context.Background(), sess, "agente:8", "bot"); err != nil {
		t.Fatal(err)
	}
	if len(rec.resolution) != 1 || rec.resolution[0] != "nectar:5|agente:8|bot" {
		t.Fatalf("got %v", rec.resolution)
	}
	if err := NewSessionManager(&mockRepo{}, 120).SetResolution(context.Background(), sess, "x", "y"); err != nil {
		t.Fatalf("sin registro no falla: %v", err)
	}
}

type mockResumer struct{ phones []string }

func (m *mockResumer) ResumeEscalationNoShow(phone string) { m.phones = append(m.phones, phone) }

// TestCheckEscalatedSessions_AgentNoShow_ReturnsToBot: el agente NUNCA respondió y se agotó la ventana
// de recordatorios → se devuelve al bot (resumer) y NO se cierra como abandono del paciente.
func TestCheckEscalatedSessions_AgentNoShow_ReturnsToBot(t *testing.T) {
	var abandoned bool
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-70 * time.Minute), // > 60 = AgentReminderMin*(Max+1)=15*4
				LastAgentMsg:   nil,                               // agente nunca respondió
				RemindersSent:  3,
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, _ string) error { abandoned = true; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	resumer := &mockResumer{}
	deps := escalationDeps(&mockInactivityBird{})
	deps.Resumer = resumer

	mgr.checkEscalatedSessions(context.Background(), deps)

	if len(resumer.phones) != 1 || resumer.phones[0] != "+57300" {
		t.Fatalf("esperaba ResumeEscalationNoShow(+57300), got %v", resumer.phones)
	}
	if abandoned {
		t.Error("NO debe marcar abandono: el agente nunca atendió (es no-show)")
	}
}

// TestCheckEscalatedSessions_ClosesWhenAgentEngaged: si el agente YA atendió y el paciente lleva >2h
// en silencio, SÍ se cierra como abandono (escalation_expired), no como no-show.
func TestCheckEscalatedSessions_ClosesWhenAgentEngaged(t *testing.T) {
	agentReplied := time.Now().Add(-100 * time.Minute)
	var abandoned bool
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-130 * time.Minute), // > EscalationCloseMin (120)
				LastAgentMsg:   &agentReplied,                      // el agente SÍ atendió
				RemindersSent:  1,
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, _ string) error { abandoned = true; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	resumer := &mockResumer{}
	deps := escalationDeps(&mockInactivityBird{})
	deps.Resumer = resumer

	mgr.checkEscalatedSessions(context.Background(), deps)

	if !abandoned {
		t.Error("debe cerrar como abandono cuando el agente atendió y el paciente lleva >2h en silencio")
	}
	if rec.expire != 1 {
		t.Errorf("esperaba 1 Expire, got %d", rec.expire)
	}
	if len(resumer.phones) != 0 {
		t.Errorf("no debe disparar no-show cuando el agente atendió, got %v", resumer.phones)
	}
}

// TestCheckEscalatedSessions_NoShowFallbackClosesWithoutResumer: sin resumer, el no-show no puede actuar;
// para no fugar la sesión, a las 2h se cierra igual aunque el agente nunca atendió (fallback defensivo).
func TestCheckEscalatedSessions_NoShowFallbackClosesWithoutResumer(t *testing.T) {
	var abandoned bool
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-130 * time.Minute),
				LastAgentMsg:   nil,
				RemindersSent:  3,
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, _ string) error { abandoned = true; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	mgr.SetEscalationRecorder(&mockEscalationRecorder{})
	deps := escalationDeps(&mockInactivityBird{}) // sin Resumer (nil)

	mgr.checkEscalatedSessions(context.Background(), deps)

	if !abandoned {
		t.Error("sin resumer, a las 2h debe cerrar igual para no fugar la sesión")
	}
}

func TestTouchAgentActivity_RecordsEscalation(t *testing.T) {
	mgr := NewSessionManager(&mockRepo{}, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	if err := mgr.TouchAgentActivity(context.Background(), "+573001234567"); err != nil {
		t.Fatal(err)
	}
	if rec.touch != 1 {
		t.Errorf("expected TouchAgent called once, got %d", rec.touch)
	}
}

func TestResumeFromEscalation_RecordsResume(t *testing.T) {
	mgr := NewSessionManager(&mockRepo{}, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	if err := mgr.ResumeFromEscalation(context.Background(), newTestSession(), "GREETING"); err != nil {
		t.Fatal(err)
	}
	if rec.resume != 1 {
		t.Errorf("expected Resume called once, got %d", rec.resume)
	}
}

func TestComplete_EscalatedRecordsClose(t *testing.T) {
	mgr := NewSessionManager(&mockRepo{}, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	sess := newTestSession()
	sess.Status = StatusEscalated
	if err := mgr.Complete(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	if rec.closeN != 1 {
		t.Errorf("expected Close called once for escalated session, got %d", rec.closeN)
	}
}

// CompleteAsNoShow: la cola vencida de Néctar deja la escalación en agent_no_show (NoShow, no Close)
// y completa la sesión igual que Complete.
func TestCompleteAsNoShow_EscalatedMarksNoShowNotClose(t *testing.T) {
	var statusSet string
	mgr := NewSessionManager(&mockRepo{
		updateStatusFn: func(_ context.Context, _ string, st string) error { statusSet = st; return nil },
	}, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	sess := newTestSession()
	sess.Status = StatusEscalated
	if err := mgr.CompleteAsNoShow(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	if rec.noShow != 1 || rec.closeN != 0 {
		t.Errorf("esperaba NoShow=1 y Close=0, got noShow=%d close=%d", rec.noShow, rec.closeN)
	}
	if sess.Status != StatusCompleted || statusSet != StatusCompleted {
		t.Errorf("la sesión debe quedar completada, got %q / %q", sess.Status, statusSet)
	}
}

func TestCompleteAsNoShow_NonEscalatedNoMark(t *testing.T) {
	mgr := NewSessionManager(&mockRepo{}, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	if err := mgr.CompleteAsNoShow(context.Background(), newTestSession()); err != nil {
		t.Fatal(err)
	}
	if rec.noShow != 0 || rec.closeN != 0 {
		t.Errorf("sin escalación no se marca nada, got noShow=%d close=%d", rec.noShow, rec.closeN)
	}
}

func TestComplete_NonEscalatedNoClose(t *testing.T) {
	mgr := NewSessionManager(&mockRepo{}, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	if err := mgr.Complete(context.Background(), newTestSession()); err != nil {
		t.Fatal(err)
	}
	if rec.closeN != 0 {
		t.Errorf("expected no Close for non-escalated session, got %d", rec.closeN)
	}
}

// M3: si Create choca con el índice único (otra ruta creó la activa primero), FindOrCreate debe
// re-leer la sesión ganadora en vez de duplicar o fallar.
func TestFindOrCreate_DuplicateActive_RereadsWinner(t *testing.T) {
	winner := &Session{ID: "winner", PhoneNumber: "+573001112233", Status: StatusActive}
	findCalls := 0
	repo := &mockRepo{
		findActiveByPhoneFn: func(_ context.Context, _ string) (*Session, error) {
			findCalls++
			if findCalls == 1 {
				return nil, nil // 1ª: no hay activa → se intenta crear
			}
			return winner, nil // tras el 1062: ya existe la ganadora
		},
		createFn: func(_ context.Context, _ *Session) error {
			return ErrActiveSessionExists // otra ruta ganó el race
		},
		getAllContextFn: func(_ context.Context, _ string) (map[string]string, error) {
			return map[string]string{"k": "v"}, nil
		},
	}
	mgr := NewSessionManager(repo, 120)

	s, isNew, err := mgr.FindOrCreate(context.Background(), "+573001112233")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if isNew {
		t.Error("expected isNew=false (re-leyó la ganadora, no creó)")
	}
	if s == nil || s.ID != "winner" {
		t.Errorf("expected winner session, got %+v", s)
	}
	if s != nil && s.Context["k"] != "v" {
		t.Error("expected context cargado de la ganadora")
	}
}

// Auditoría ciclo 129/130: la sesión que ocupa el cupo del teléfono puede estar VENCIDA (típico de una
// escalación que nadie cerró). El índice único uq_active_phone NO mira expires_at, pero
// FindActiveByPhone SÍ → la rama de recuperación del race quedaba ciega, devolvía el error y el paciente
// recibía "estamos experimentando dificultades técnicas" en CADA mensaje (9 ocurrencias en 5 días).
// La recuperación debe mirar la MISMA vista que el índice: FindCurrentByPhone.
func TestFindOrCreate_DuplicateActiveButExpired_RereadsWithCurrentView(t *testing.T) {
	phantom := &Session{
		ID:          "phantom",
		PhoneNumber: "+573001112233",
		Status:      StatusEscalated,
		ExpiresAt:   time.Now().Add(-2 * time.Hour), // vencida: invisible para FindActiveByPhone
	}
	repo := &mockRepo{
		findActiveByPhoneFn: func(_ context.Context, _ string) (*Session, error) {
			return nil, nil // filtra expires_at > NOW() → nunca ve la fantasma
		},
		findCurrentByPhoneFn: func(_ context.Context, _ string) (*Session, error) {
			return phantom, nil // vista del índice único: activa o escalada, sin filtrar vencimiento
		},
		createFn: func(_ context.Context, _ *Session) error {
			return ErrActiveSessionExists // el INSERT choca contra la fantasma
		},
		getAllContextFn: func(_ context.Context, _ string) (map[string]string, error) {
			return map[string]string{"k": "v"}, nil
		},
	}
	mgr := NewSessionManager(repo, 120)

	s, isNew, err := mgr.FindOrCreate(context.Background(), "+573001112233")
	if err != nil {
		t.Fatalf("expected recovery from phantom session, got error %v", err)
	}
	if isNew {
		t.Error("expected isNew=false (recuperó la fantasma, no creó)")
	}
	if s == nil || s.ID != "phantom" {
		t.Errorf("expected phantom session, got %+v", s)
	}
	if s != nil && s.Context["k"] != "v" {
		t.Error("expected context cargado de la fantasma")
	}
}

// TestCheckEscalatedSessions_NoShowAnchorsToEscalatedAt: el reloj del no-show debe anclarse
// a CUÁNDO SE ESCALÓ (escalated_at), no solo al último mensaje del paciente. Incidente
// 11/12-ago-2026: una re-escalación heredaba el last_patient_msg viejo (>300min) y el
// no-show re-disparaba al MINUTO (tick del checker), cerrando el bucle no-show↔escalación
// (1 WhatsApp/min por paciente toda la noche). Una escalación RECIENTE, aunque el paciente
// lleve horas callado, debe esperar su ventana completa.
func TestCheckEscalatedSessions_NoShowAnchorsToEscalatedAt(t *testing.T) {
	escalatedRecently := time.Now().Add(-1 * time.Minute) // re-escalada hace 1 min
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-10 * time.Hour), // paciente callado hace 10h
				LastAgentMsg:   nil,
				RemindersSent:  3,
				EscalatedAt:    escalatedRecently,
			}}, nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	mgr.SetEscalationRecorder(&mockEscalationRecorder{})
	resumer := &mockResumer{}
	deps := escalationDeps(&mockInactivityBird{})
	deps.Resumer = resumer

	mgr.checkEscalatedSessions(context.Background(), deps)

	if len(resumer.phones) != 0 {
		t.Fatalf("escalación de hace 1min NO debe disparar no-show aunque el paciente lleve 10h callado (bucle), got %v", resumer.phones)
	}
}

// ---------------------------------------------------------------------------
// Anti-bucle del recordatorio de inactividad (misma clase que el incidente
// 11/12-ago-2026): el "¿Sigues ahí?" se enviaba ANTES de marcar
// inactivity_reminders=1; si el SetContext fallaba persistentemente, el checker
// (tick de 1 min) reenviaba el texto CADA MINUTO y, como el cierre exigía la
// marca (Reminders >= 1), la sesión tampoco se cerraba nunca: envío sin cota.
// ---------------------------------------------------------------------------

// TestCheckInactiveSessions_MarkBeforeSend: claim-then-send. Si la marca NO se
// puede persistir, NO se envía (fail-closed): perder un recordatorio de cortesía
// es barato; un reenvío por minuto sin tope no.
func TestCheckInactiveSessions_MarkBeforeSend(t *testing.T) {
	bird := &mockInactivityBird{}
	repo := &mockRepo{
		findInactiveFn: func(_ context.Context, _ int) ([]InactiveSession, error) {
			return []InactiveSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				CurrentState: "UPLOAD_MEDICAL_ORDER", // estado con trámite → recordatorio "vale"
				LastActivity: time.Now().Add(-20 * time.Minute),
				Reminders:    0,
			}}, nil
		},
		setContextFn: func(_ context.Context, _, _, _ string) error {
			return context.DeadlineExceeded // la marca NO persiste
		},
	}
	mgr := NewSessionManager(repo, 120)
	mgr.checkInactiveSessions(context.Background(), InactivityDeps{
		BirdClient: bird, ReminderMin: 15, CloseMin: 120,
	})

	if len(bird.sentTexts) != 0 {
		t.Fatalf("si la marca no persiste NO se debe enviar (fail-closed, anti-bucle); enviados: %v", bird.sentTexts)
	}
}

// TestCheckInactiveSessions_FallbackCloseWithoutMark: si la marca nunca se logró
// persistir (Reminders==0), la sesión igual debe cerrarse al pasar
// CloseMin+ReminderMin — sin esto quedaba inmortal y reevaluada cada minuto.
func TestCheckInactiveSessions_FallbackCloseWithoutMark(t *testing.T) {
	closed := ""
	bird := &mockInactivityBird{}
	repo := &mockRepo{
		findInactiveFn: func(_ context.Context, _ int) ([]InactiveSession, error) {
			return []InactiveSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				CurrentState: "UPLOAD_MEDICAL_ORDER",
				LastActivity: time.Now().Add(-140 * time.Minute), // > CloseMin+ReminderMin (135)
				Reminders:    0,                                  // la marca nunca se persistió
			}}, nil
		},
		setContextFn: func(_ context.Context, _, _, _ string) error {
			return context.DeadlineExceeded
		},
		updateStatusFn: func(_ context.Context, sessionID, status string) error {
			if status == StatusAbandoned {
				closed = sessionID
			}
			return nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	mgr.checkInactiveSessions(context.Background(), InactivityDeps{
		BirdClient: bird, ReminderMin: 15, CloseMin: 120,
	})

	if closed != "s1" {
		t.Fatal("la sesión debe cerrarse por inactividad aunque la marca del recordatorio nunca se haya podido persistir (sesión inmortal)")
	}
	if len(bird.sentTexts) != 0 {
		t.Fatalf("pasado CloseMin no debe enviarse recordatorio, got %v", bird.sentTexts)
	}
}

// TestCheckEscalatedSessions_ReminderFailureConsumesAttempt (endurecimiento anti-retry-1/min):
// si SendInternalText falla con un error GENÉRICO persistente, el checker (tick 1 min) reintentaba
// cada minuto sin avanzar RemindersSent (BUG-005 solo cubrió ErrConversationNotActive). El fallo
// debe CONSUMIR el intento: el siguiente espera su ventana (ReminderMin) y el total queda acotado
// a AgentReminderMax, igual que los éxitos.
func TestCheckEscalatedSessions_ReminderFailureConsumesAttempt(t *testing.T) {
	incremented := 0
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
				LastPatientMsg: time.Now().Add(-16 * time.Minute), // vencido el 1er recordatorio (15)
				LastAgentMsg:   nil,
				RemindersSent:  0,
				EscalatedAt:    time.Now().Add(-16 * time.Minute),
			}}, nil
		},
		incrementRemFn: func(_ context.Context, _ string) error { incremented++; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	mgr.SetEscalationRecorder(&mockEscalationRecorder{})
	bird := &mockInactivityBird{internalSendErr: fmt.Errorf("bird 500 persistente")}
	deps := escalationDeps(bird)

	mgr.checkEscalatedSessions(context.Background(), deps)

	if incremented != 1 {
		t.Fatalf("el fallo genérico del recordatorio debe consumir el intento (IncrementAgentReminders), got %d", incremented)
	}
}

// ---------------------------------------------------------------------------
// Sesiones de Néctar en el checker de escalaciones: la cola es de Néctar, así que el bot
// no corre ni el no-show ni los recordatorios al agente; solo cierra por silencio del paciente.
// ---------------------------------------------------------------------------

// TestCheckEscalated_NectarSkipsNoShowAndReminders: una sesión de Néctar sin respuesta del
// agente a los 400 min no dispara el Resumer ni el recordatorio interno.
func TestCheckEscalated_NectarSkipsNoShowAndReminders(t *testing.T) {
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "nectar:7", ConversationID: "7",
				LastPatientMsg: time.Now().Add(-400 * time.Minute),
				EscalatedAt:    time.Now().Add(-400 * time.Minute),
				LastAgentMsg:   nil,
			}}, nil
		},
	}
	mgr := NewSessionManager(repo, 120)
	bird := &mockInactivityBird{}
	resumer := &mockResumer{}
	deps := escalationDeps(bird)
	deps.NectarEscalationCloseMin = 1000 // aislar: que el cierre por silencio no actúe
	deps.Resumer = resumer

	mgr.checkEscalatedSessions(context.Background(), deps)

	if len(resumer.phones) != 0 {
		t.Errorf("Néctar no debe disparar no-show, got %v", resumer.phones)
	}
	if len(bird.internalTexts) != 0 || len(bird.sentTexts) != 0 {
		t.Errorf("Néctar no debe recibir recordatorios, got internal=%d patient=%d",
			len(bird.internalTexts), len(bird.sentTexts))
	}
}

// TestCheckEscalated_NectarClosesByPatientSilence: el silencio del paciente sí cierra, aun
// sin que el agente haya respondido y con Resumer cableado (en Bird eso iría al no-show).
func TestCheckEscalated_NectarClosesByPatientSilence(t *testing.T) {
	abandoned := ""
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "nectar:7", ConversationID: "7",
				LastPatientMsg: time.Now().Add(-(nectarCloseMinForTest + 10) * time.Minute),
				EscalatedAt:    time.Now().Add(-(nectarCloseMinForTest + 10) * time.Minute),
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	bird := &mockInactivityBird{}
	resumer := &mockResumer{}
	deps := escalationDeps(bird)
	deps.Resumer = resumer

	mgr.checkEscalatedSessions(context.Background(), deps)

	if abandoned != "s1" {
		t.Errorf("esperaba s1 abandonada, got %q", abandoned)
	}
	if rec.expire != 1 || bird.closedFeeds != 1 {
		t.Errorf("esperaba 1 Expire y 1 cierre de feed, got expire=%d feeds=%d", rec.expire, bird.closedFeeds)
	}
	if len(resumer.phones) != 0 {
		t.Errorf("no debe haber no-show, got %v", resumer.phones)
	}
}

// TestCloseEscalatedBySilence_NectarNotMineIsSuccess: CloseFeedItems devuelve nil tras el 404
// interno de Néctar (ErrNotMine absorbido): el cierre se completa igual.
func TestCloseEscalatedBySilence_NectarNotMineIsSuccess(t *testing.T) {
	abandoned := ""
	repo := &mockRepo{
		markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	rec := &mockEscalationRecorder{}
	mgr.SetEscalationRecorder(rec)
	bird := &mockInactivityBird{}

	s := EscalatedSession{ID: "s9", PhoneNumber: "nectar:9", ConversationID: "9"}
	mgr.closeEscalatedBySilence(context.Background(), escalationDeps(bird), s, 130*time.Minute)

	if abandoned != "s9" {
		t.Errorf("esperaba s9 abandonada, got %q", abandoned)
	}
	if rec.expire != 1 {
		t.Errorf("esperaba 1 Expire, got %d", rec.expire)
	}
}

// TestCheckEscalated_QueuedExemptSkipsEverything: una escalación encolada para el próximo día
// no se cierra por silencio ni dispara no-show mientras dure la exención.
func TestCheckEscalated_QueuedExemptSkipsEverything(t *testing.T) {
	abandoned := ""
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "nectar:7", ConversationID: "7",
				LastPatientMsg: time.Now().Add(-600 * time.Minute),
				EscalatedAt:    time.Now().Add(-600 * time.Minute), QueuedForNextDay: true,
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	bird := &mockInactivityBird{}
	deps := escalationDeps(bird)
	deps.NextOpen = func(time.Time) time.Time { return time.Now().Add(time.Hour) }

	mgr.checkEscalatedSessions(context.Background(), deps)

	if abandoned != "" || bird.closedFeeds != 0 {
		t.Errorf("la encolada no debe cerrarse, abandoned=%q feeds=%d", abandoned, bird.closedFeeds)
	}
}

// ExtendExpiry estira el vencimiento y NUNCA lo acorta.
func TestExtendExpiry_ExtendsButNeverShortens(t *testing.T) {
	var calls int
	var persisted time.Time
	repo := &mockRepo{renewExpiryFn: func(_ context.Context, _ string, expiresAt time.Time) error {
		calls++
		persisted = expiresAt
		return nil
	}}
	mgr := NewSessionManager(repo, 120)
	sess := &Session{ID: "s1", ExpiresAt: time.Now().Add(time.Hour)}

	until := time.Now().Add(30 * time.Hour)
	if err := mgr.ExtendExpiry(context.Background(), sess, until); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !persisted.Equal(until) || !sess.ExpiresAt.Equal(until) {
		t.Fatalf("debía estirar a %s: calls=%d persisted=%s mem=%s", until, calls, persisted, sess.ExpiresAt)
	}

	if err := mgr.ExtendExpiry(context.Background(), sess, time.Now()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !sess.ExpiresAt.Equal(until) {
		t.Fatalf("no debía acortar: calls=%d mem=%s", calls, sess.ExpiresAt)
	}
}

// RenewTimeout (el comando del agente) tampoco acorta un vencimiento extendido: una escalación
// encolada para el próximo día hábil que el agente toca no vuelve al TTL normal.
func TestRenewTimeout_NeverShortensExtendedExpiry(t *testing.T) {
	var persisted time.Time
	repo := &mockRepo{renewExpiryFn: func(_ context.Context, _ string, expiresAt time.Time) error {
		persisted = expiresAt
		return nil
	}}
	mgr := NewSessionManager(repo, 120)
	extended := time.Now().Add(30 * time.Hour)
	sess := &Session{ID: "s1", ExpiresAt: extended}

	if err := mgr.RenewTimeout(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	if !persisted.Equal(extended) || !sess.ExpiresAt.Equal(extended) {
		t.Fatalf("no debía acortar: persisted=%s mem=%s want %s", persisted, sess.ExpiresAt, extended)
	}
}

// TouchPatientActivity renueva el TTL pero NUNCA acorta un vencimiento extendido (la escalación
// encolada para el próximo día hábil vive hasta la apertura + 8 h).
func TestTouchPatientActivity_NeverShortensExtendedExpiry(t *testing.T) {
	var persisted time.Time
	repo := &mockRepo{touchPatientFn: func(_ context.Context, _ string, expiresAt time.Time) error {
		persisted = expiresAt
		return nil
	}}
	mgr := NewSessionManager(repo, 120)
	extended := time.Now().Add(30 * time.Hour)
	sess := &Session{ID: "s1", ExpiresAt: extended}

	if err := mgr.TouchPatientActivity(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	if !persisted.Equal(extended) || !sess.ExpiresAt.Equal(extended) {
		t.Fatalf("no debía acortar: persisted=%s mem=%s want %s", persisted, sess.ExpiresAt, extended)
	}

	// Con un vencimiento menor (el caso normal, y siempre el de Bird) renueva como siempre.
	sess.ExpiresAt = time.Now().Add(time.Minute)
	before := time.Now()
	if err := mgr.TouchPatientActivity(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	if sess.ExpiresAt.Before(before.Add(119 * time.Minute)) {
		t.Fatalf("debía renovar a now+timeout: %s", sess.ExpiresAt)
	}
}

// TestCheckEscalated_NectarQueuedMeasuresSilenceFromOpening (C1): una escalación encolada a las
// 18:30 trae ~12 h de "silencio" medido desde el último mensaje del paciente. Al abrir (07:00) la
// exención caduca; en el primer tick posterior (07:05) NO debe cerrarse por abandono: el silencio
// se cuenta desde la apertura, no desde la víspera.
func TestCheckEscalated_NectarQueuedMeasuresSilenceFromOpening(t *testing.T) {
	now := time.Now()
	opening := now.Add(-5 * time.Minute)       // 07:00
	escalatedAt := now.Add(-755 * time.Minute) // 18:30 de la víspera
	abandoned := ""
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "nectar:7", ConversationID: "7",
				LastPatientMsg: escalatedAt, EscalatedAt: escalatedAt, QueuedForNextDay: true,
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	mgr.SetEscalationRecorder(&mockEscalationRecorder{})
	bird := &mockInactivityBird{}
	deps := escalationDeps(bird)
	deps.NextOpen = func(time.Time) time.Time { return opening }

	mgr.checkEscalatedSessions(context.Background(), deps)

	if abandoned != "" || bird.closedFeeds != 0 {
		t.Fatalf("la encolada no debe cerrarse 5 min después de abrir, abandoned=%q feeds=%d", abandoned, bird.closedFeeds)
	}
}

// TestCheckEscalated_NectarQueuedClosesLongAfterOpening (C1): si el paciente nunca vuelve, la
// red de seguridad sí cierra una vez pasado el umbral contado DESDE la apertura.
func TestCheckEscalated_NectarQueuedClosesLongAfterOpening(t *testing.T) {
	now := time.Now()
	opening := now.Add(-(nectarCloseMinForTest + 5) * time.Minute)
	escalatedAt := opening.Add(-750 * time.Minute)
	abandoned := ""
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "nectar:7", ConversationID: "7",
				LastPatientMsg: escalatedAt, EscalatedAt: escalatedAt, QueuedForNextDay: true,
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	mgr.SetEscalationRecorder(&mockEscalationRecorder{})
	bird := &mockInactivityBird{}
	deps := escalationDeps(bird)
	deps.NextOpen = func(time.Time) time.Time { return opening }

	mgr.checkEscalatedSessions(context.Background(), deps)

	if abandoned != "s1" {
		t.Fatalf("pasado el umbral desde la apertura debe cerrarse, abandoned=%q", abandoned)
	}
}

// TestCheckEscalated_NectarUsesOwnThreshold (I1): Néctar no manda mensaje_entrante mientras el
// agente es dueño de la conversación, así que last_patient_msg_at no se mueve. Una atención de
// 3 h NO debe abandonar la sesión con el umbral de Bird (120); el de Néctar es más largo.
func TestCheckEscalated_NectarUsesOwnThreshold(t *testing.T) {
	abandoned := ""
	repo := &mockRepo{
		findEscalatedFn: func(_ context.Context) ([]EscalatedSession, error) {
			return []EscalatedSession{{
				ID: "s1", PhoneNumber: "nectar:7", ConversationID: "7",
				LastPatientMsg: time.Now().Add(-180 * time.Minute),
				EscalatedAt:    time.Now().Add(-180 * time.Minute),
			}}, nil
		},
		markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil },
	}
	mgr := NewSessionManager(repo, 120)
	mgr.SetEscalationRecorder(&mockEscalationRecorder{})
	bird := &mockInactivityBird{}
	deps := escalationDeps(bird) // EscalationCloseMin=120 (Bird)

	mgr.checkEscalatedSessions(context.Background(), deps)

	if abandoned != "" {
		t.Fatalf("una atención de Néctar de 3 h no debe cerrarse con el umbral de Bird, abandoned=%q", abandoned)
	}
}

// TestSessionCreate_StoresContactIdentifier: el contacto de Néctar queda en la columna
// (sessions.contact_identifier) y en el contexto; repetirlo no vuelve a escribir.
func TestSessionCreate_StoresContactIdentifier(t *testing.T) {
	var colWrites, ctxWrites []string
	repo := &mockRepo{
		setContactFn: func(_ context.Context, id, contact string) error {
			colWrites = append(colWrites, id+"="+contact)
			return nil
		},
		setContextFn: func(_ context.Context, id, key, value string) error {
			ctxWrites = append(ctxWrites, id+":"+key+"="+value)
			return nil
		},
	}
	mgr := NewSessionManager(repo, 30)
	s, isNew, err := mgr.FindOrCreate(context.Background(), "nectar:77")
	if err != nil || !isNew {
		t.Fatalf("isNew=%v err=%v", isNew, err)
	}

	if err := mgr.AttachContact(context.Background(), s, "573001112233"); err != nil {
		t.Fatal(err)
	}
	if s.ContactIdentifier != "573001112233" || s.GetContext(CtxContactIdentifier) != "573001112233" {
		t.Fatalf("en memoria: col=%q ctx=%q", s.ContactIdentifier, s.GetContext(CtxContactIdentifier))
	}
	if len(colWrites) != 1 || colWrites[0] != s.ID+"=573001112233" {
		t.Fatalf("columna: %v", colWrites)
	}
	if len(ctxWrites) != 1 || ctxWrites[0] != s.ID+":contact_identifier=573001112233" {
		t.Fatalf("contexto: %v", ctxWrites)
	}

	// Mismo contacto: no se reescribe. Vacío: no borra nada.
	_ = mgr.AttachContact(context.Background(), s, "573001112233")
	_ = mgr.AttachContact(context.Background(), s, "")
	if len(colWrites) != 1 || len(ctxWrites) != 1 || s.ContactIdentifier != "573001112233" {
		t.Fatalf("repetido o vacío no escribe: col=%v ctx=%v", colWrites, ctxWrites)
	}

	// El contexto se borró (ClearAllContext al reiniciar) pero la columna sigue: se repone el contexto.
	s.Context = map[string]string{}
	_ = mgr.AttachContact(context.Background(), s, "573001112233")
	if len(ctxWrites) != 2 || s.GetContext(CtxContactIdentifier) != "573001112233" {
		t.Fatalf("contexto repuesto: %v", ctxWrites)
	}
	if len(colWrites) != 1 {
		t.Fatalf("la columna ya estaba: %v", colWrites)
	}
}

func TestContactPhoneOf(t *testing.T) {
	cases := []struct {
		name string
		sess *Session
		want string
	}{
		{"columna E.164 sin «+»", &Session{ContactIdentifier: "573001112233"}, "+573001112233"},
		{"solo contexto", &Session{Context: map[string]string{CtxContactIdentifier: "573001112233"}}, "+573001112233"},
		{"BSUID", &Session{ContactIdentifier: "CO.3001112233"}, ""},
		{"vacío", &Session{}, ""},
		{"nil", nil, ""},
	}
	for _, tc := range cases {
		if got := ContactPhoneOf(tc.sess); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
