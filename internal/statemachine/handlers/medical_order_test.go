package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// --- Mock OCR service ---
type mockOCRServer struct {
	handler http.HandlerFunc
}

func newMockOCRServer(response string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.Write([]byte(response))
	}))
}

// --- Mock procedure repo ---
type mockProcedureRepo struct {
	findByCodeFn    func(ctx context.Context, code string) (*domain.Procedure, error)
	searchByNameFn  func(ctx context.Context, name string) ([]domain.Procedure, error)
	findAllActiveFn func(ctx context.Context) ([]domain.Procedure, error)
	subjectTypeFn   func(ctx context.Context, code string) (int, error)
}

func (m *mockProcedureRepo) FindByCode(ctx context.Context, code string) (*domain.Procedure, error) {
	if m.findByCodeFn != nil {
		return m.findByCodeFn(ctx, code)
	}
	return nil, nil
}

func (m *mockProcedureRepo) SearchByName(ctx context.Context, name string) ([]domain.Procedure, error) {
	if m.searchByNameFn != nil {
		return m.searchByNameFn(ctx, name)
	}
	return nil, nil
}

func (m *mockProcedureRepo) FindByID(ctx context.Context, id int) (*domain.Procedure, error) {
	return nil, nil
}

func (m *mockProcedureRepo) FindAllActive(ctx context.Context) ([]domain.Procedure, error) {
	if m.findAllActiveFn != nil {
		return m.findAllActiveFn(ctx)
	}
	return nil, nil
}

func (m *mockProcedureRepo) FindSubjectTypeForCups(ctx context.Context, cupsCode string) (int, error) {
	if m.subjectTypeFn != nil {
		return m.subjectTypeFn(ctx, cupsCode)
	}
	return 0, nil
}

func (m *mockProcedureRepo) FindMedicosForCups(_ context.Context, _ string) ([]int, error) {
	return nil, nil
}

func (m *mockProcedureRepo) FindCupsForDoctorAndAsuntos(_ context.Context, _ int, _ []int) ([]string, error) {
	return nil, nil
}

// wrapOpenAIResponse wraps a content string into a full OpenAI API response JSON.
func wrapOpenAIResponse(content string) string {
	resp := map[string]interface{}{
		"choices": []map[string]interface{}{
			{"message": map[string]string{"content": content}},
		},
	}
	b, _ := json.Marshal(resp)
	return string(b)
}

// --- Tests lista de espera up-front ---

func TestAskMedicalOrder_ShowsWaitingList(t *testing.T) {
	repo := &testutil.MockWaitingListCreator{
		GetActiveByPatientFn: func(_ context.Context, _ string) ([]domain.WaitingListEntry, error) {
			return []domain.WaitingListEntry{
				{ID: "w1", CupsCode: "870102", CupsName: "RADIOGRAFIA DE ORBITAS", CreatedAt: time.Now()},
				{ID: "w2", CupsCode: "883443", CupsName: "RESONANCIA DE PLACENTA", CreatedAt: time.Now()},
			}, nil
		},
	}
	sess := testSess(sm.StateAskMedicalOrder)
	sess.SetContext("patient_id", "123")
	res, err := askMedicalOrderHandler(repo, nil, nil, nil)(context.Background(), sess, textM("x"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateSelectWaitingList {
		t.Errorf("esperaba SELECT_WAITING_LIST, got %s", res.NextState)
	}
}

func TestAskMedicalOrder_NoWaitingList_Proceeds(t *testing.T) {
	repo := &testutil.MockWaitingListCreator{
		GetActiveByPatientFn: func(_ context.Context, _ string) ([]domain.WaitingListEntry, error) {
			return nil, nil
		},
	}
	sess := testSess(sm.StateAskMedicalOrder)
	sess.SetContext("patient_id", "123")
	res, err := askMedicalOrderHandler(repo, nil, nil, nil)(context.Background(), sess, textM("x"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("sin espera esperaba UPLOAD_MEDICAL_ORDER, got %s", res.NextState)
	}
}

func TestAskMedicalOrder_SkipsWhenOfferDone(t *testing.T) {
	called := false
	repo := &testutil.MockWaitingListCreator{
		GetActiveByPatientFn: func(_ context.Context, _ string) ([]domain.WaitingListEntry, error) {
			called = true
			return []domain.WaitingListEntry{{ID: "w1", CupsName: "X"}}, nil
		},
	}
	sess := testSess(sm.StateAskMedicalOrder)
	sess.SetContext("patient_id", "123")
	sess.SetContext("wl_offer_done", "1") // ya se ofreció (eligió "nueva")
	res, err := askMedicalOrderHandler(repo, nil, nil, nil)(context.Background(), sess, textM("x"))
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("no debió volver a consultar la lista de espera")
	}
	if res.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("esperaba UPLOAD_MEDICAL_ORDER, got %s", res.NextState)
	}
}

func TestSelectWaitingList_PickEntry_GoesToSearchSlots(t *testing.T) {
	entry := &domain.WaitingListEntry{
		ID: "w1", CupsCode: "870102", CupsName: "RADIOGRAFIA DE ORBITAS", Espacios: 2,
		ProcedureType: "RX", ContractCode: "4", ProceduresJSON: "[]", IsContrasted: true,
	}
	repo := &testutil.MockWaitingListCreator{
		FindByIDFn: func(_ context.Context, id string) (*domain.WaitingListEntry, error) {
			if id == "w1" {
				return entry, nil
			}
			return nil, nil
		},
	}
	sess := testSess(sm.StateSelectWaitingList)
	res, err := selectWaitingListHandler(repo)(context.Background(), sess, postbackM("w1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateSearchSlots {
		t.Fatalf("esperaba SEARCH_SLOTS, got %s", res.NextState)
	}
	checks := map[string]string{
		"cups_code":             "870102",
		"espacios":              "2",
		"is_contrasted":         "1",
		"from_waiting_list":     "1",
		"waiting_list_entry_id": "w1",
		"wl_offer_done":         "1",
	}
	for k, want := range checks {
		if res.UpdateCtx[k] != want {
			t.Errorf("ctx[%s]=%q, esperaba %q", k, res.UpdateCtx[k], want)
		}
	}
}

func TestSelectWaitingList_New_GoesToAskOrder(t *testing.T) {
	repo := &testutil.MockWaitingListCreator{}
	sess := testSess(sm.StateSelectWaitingList)
	res, err := selectWaitingListHandler(repo)(context.Background(), sess, postbackM("wl_new"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateAskMedicalOrder {
		t.Errorf("esperaba ASK_MEDICAL_ORDER, got %s", res.NextState)
	}
	if res.UpdateCtx["wl_offer_done"] != "1" {
		t.Errorf("wl_offer_done=%q, esperaba 1", res.UpdateCtx["wl_offer_done"])
	}
}

// --- Tests ---

func TestAskMedicalOrder_Automatic(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateAskMedicalOrder, askMedicalOrderHandler(nil, nil, nil, nil))

	sess := testSess(sm.StateAskMedicalOrder)
	result, err := m.Process(context.Background(), sess, textM("any"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER, got %s", result.NextState)
	}
}

// TestAskMedicalOrder_MedicationFlowDiverts: con medication_flow=1, el flujo NO pide la orden; desvía
// a la validación SANITAS de medicamentos (punto único de intercepción del flujo reutilizado de agendar).
func TestAskMedicalOrder_MedicationFlowDiverts(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateAskMedicalOrder, askMedicalOrderHandler(nil, nil, nil, nil))

	sess := testSess(sm.StateAskMedicalOrder)
	sess.SetContext("medication_flow", "1")
	result, err := m.Process(context.Background(), sess, textM("x"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateMedicationCheckSanitas {
		t.Errorf("esperaba MEDICATION_CHECK_SANITAS, got %s", result.NextState)
	}
}

func TestUploadMedicalOrder_TextReceived(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(nil, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, textM("hello"))
	if err != nil {
		t.Fatal(err)
	}
	// Should stay in same state asking for image
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER, got %s", result.NextState)
	}
}

func TestUploadMedicalOrder_RetryPostback(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(nil, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, postbackM("retry_photo"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER, got %s", result.NextState)
	}
}

func TestUploadMedicalOrder_EscalateAgentPostback(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(nil, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, postbackM("escalate_agent"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateEscalateToAgent {
		t.Errorf("expected ESCALATE_TO_AGENT, got %s", result.NextState)
	}
}

func TestAskManualCups_TooShort(t *testing.T) {
	procRepo := &mockProcedureRepo{}
	m := sm.NewMachine()
	m.Register(sm.StateAskManualCups, askManualCupsHandler(procRepo))

	sess := testSess(sm.StateAskManualCups)
	result, err := m.Process(context.Background(), sess, textM("ab"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateAskManualCups {
		t.Errorf("expected ASK_MANUAL_CUPS (retry), got %s", result.NextState)
	}
}

func TestAskManualCups_SingleResult(t *testing.T) {
	procRepo := &mockProcedureRepo{
		searchByNameFn: func(ctx context.Context, name string) ([]domain.Procedure, error) {
			return []domain.Procedure{
				{ID: 1, Code: "890271", Name: "Electromiografia", RequiredSpaces: 2},
			}, nil
		},
	}

	m := sm.NewMachine()
	m.Register(sm.StateAskManualCups, askManualCupsHandler(procRepo))

	sess := testSess(sm.StateAskManualCups)
	result, err := m.Process(context.Background(), sess, textM("electro"))
	if err != nil {
		t.Fatal(err)
	}
	// Single result → auto-select → next state
	if result.NextState != sm.StateCheckSpecialCups {
		t.Errorf("expected CHECK_SPECIAL_CUPS, got %s", result.NextState)
	}
	// Check context was set
	found := false
	for k, v := range result.UpdateCtx {
		if k == "cups_code" && v == "890271" {
			found = true
		}
	}
	if !found {
		t.Error("expected cups_code=890271 in UpdateCtx")
	}
}

func TestAskManualCups_MultipleResults(t *testing.T) {
	procRepo := &mockProcedureRepo{
		searchByNameFn: func(ctx context.Context, name string) ([]domain.Procedure, error) {
			return []domain.Procedure{
				{ID: 1, Code: "890271", Name: "Electromiografia"},
				{ID: 2, Code: "890272", Name: "Electroencefalograma"},
			}, nil
		},
	}

	m := sm.NewMachine()
	m.Register(sm.StateAskManualCups, askManualCupsHandler(procRepo))

	sess := testSess(sm.StateAskManualCups)
	result, err := m.Process(context.Background(), sess, textM("electro"))
	if err != nil {
		t.Fatal(err)
	}
	// Multiple results → show list → SELECT_PROCEDURE
	if result.NextState != sm.StateSelectProcedure {
		t.Errorf("expected SELECT_PROCEDURE, got %s", result.NextState)
	}
}

func TestAskManualCups_NoResults(t *testing.T) {
	procRepo := &mockProcedureRepo{
		searchByNameFn: func(ctx context.Context, name string) ([]domain.Procedure, error) {
			return []domain.Procedure{}, nil
		},
	}

	m := sm.NewMachine()
	m.Register(sm.StateAskManualCups, askManualCupsHandler(procRepo))

	sess := testSess(sm.StateAskManualCups)
	result, err := m.Process(context.Background(), sess, textM("xyzabc"))
	if err != nil {
		t.Fatal(err)
	}
	// No results → stay in same state
	if result.NextState != sm.StateAskManualCups {
		t.Errorf("expected ASK_MANUAL_CUPS, got %s", result.NextState)
	}
}

func TestSelectProcedure_ValidPostback(t *testing.T) {
	procs := []struct {
		ID             int    `json:"ID"`
		Code           string `json:"Code"`
		Name           string `json:"Name"`
		ServiceName    string `json:"ServiceName"`
		RequiredSpaces int    `json:"RequiredSpaces"`
	}{
		{ID: 10, Code: "890271", Name: "Electromiografia", ServiceName: "Neurofisiologia", RequiredSpaces: 2},
	}
	procsJSON, _ := json.Marshal(procs)

	m := sm.NewMachine()
	m.Register(sm.StateSelectProcedure, selectProcedureHandler())

	sess := testSess(sm.StateSelectProcedure)
	sess.Context["search_procedures_json"] = string(procsJSON)

	msg := bird.InboundMessage{
		ID: "msg-1", Phone: "+573001234567",
		MessageType: "text", IsPostback: true,
		PostbackPayload: fmt.Sprintf("%d", 10), Text: "10",
	}
	result, err := m.Process(context.Background(), sess, msg)
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateCheckSpecialCups {
		t.Errorf("expected CHECK_SPECIAL_CUPS, got %s", result.NextState)
	}
}

func TestSelectProcedure_TextFallback(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateSelectProcedure, selectProcedureHandler())

	sess := testSess(sm.StateSelectProcedure)
	result, err := m.Process(context.Background(), sess, textM("resonancia"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateAskManualCups {
		t.Errorf("expected ASK_MANUAL_CUPS, got %s", result.NextState)
	}
}

func TestConfirmOCRResult_Correct(t *testing.T) {
	cups := []services.CUPSEntry{{Code: "890271", Name: "Electromiografia", Quantity: 1}}
	cupsJSON, _ := json.Marshal(cups)

	m := sm.NewMachine()
	m.Register(sm.StateConfirmOCRResult, confirmOCRResultHandler(&mockProcedureRepo{}, nil, nil))

	sess := testSess(sm.StateConfirmOCRResult)
	sess.Context["ocr_cups_json"] = string(cupsJSON)

	result, err := m.Process(context.Background(), sess, postbackM("ocr_correct"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateCheckSpecialCups {
		t.Errorf("expected CHECK_SPECIAL_CUPS, got %s", result.NextState)
	}
}

func TestConfirmOCRResult_Incorrect(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateConfirmOCRResult, confirmOCRResultHandler(&mockProcedureRepo{}, nil, nil))

	sess := testSess(sm.StateConfirmOCRResult)
	result, err := m.Process(context.Background(), sess, postbackM("ocr_incorrect"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER, got %s", result.NextState)
	}
}

// --- uploadMedicalOrderHandler image tests ---

// newMockFileServer creates a test server that serves JPEG bytes (for AnalyzeDocument download).
func newMockFileServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}) // JPEG magic bytes
	}))
}

func imageMsg(url string) bird.InboundMessage {
	return bird.InboundMessage{
		ID:          "msg-img",
		Phone:       "+573001234567",
		MessageType: "image",
		ImageURL:    url,
		ReceivedAt:  time.Now(),
	}
}

func documentMsg(url string) bird.InboundMessage {
	return bird.InboundMessage{
		ID:          "msg-doc",
		Phone:       "+573001234567",
		MessageType: "document",
		DocumentURL: url,
		ReceivedAt:  time.Now(),
	}
}

func TestUploadMedicalOrder_ImageSuccess(t *testing.T) {
	ocrResponse := `{"choices":[{"message":{"content":"{\"cups\":[{\"cups_code\":\"890271\",\"cups_name\":\"EMG\",\"quantity\":1}],\"entity\":\"\",\"error\":\"\"}"}}]}`
	ocrSrv := newMockOCRServer(ocrResponse)
	defer ocrSrv.Close()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	ocrSvc := services.NewOCRServiceForTest(ocrSrv.URL)

	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(ocrSvc, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, imageMsg(fileSrv.URL+"/order.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateValidateOCR {
		t.Errorf("expected VALIDATE_OCR, got %s", result.NextState)
	}
	if result.UpdateCtx["ocr_cups_json"] == "" {
		t.Error("expected ocr_cups_json to be set")
	}
}

func TestUploadMedicalOrder_DocumentSuccess(t *testing.T) {
	ocrResponse := `{"choices":[{"message":{"content":"{\"cups\":[{\"cups_code\":\"890271\",\"cups_name\":\"EMG\",\"quantity\":1}],\"entity\":\"\",\"error\":\"\"}"}}]}`
	ocrSrv := newMockOCRServer(ocrResponse)
	defer ocrSrv.Close()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	ocrSvc := services.NewOCRServiceForTest(ocrSrv.URL)

	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(ocrSvc, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, documentMsg(fileSrv.URL+"/order.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateValidateOCR {
		t.Errorf("expected VALIDATE_OCR, got %s", result.NextState)
	}
	if result.UpdateCtx["ocr_cups_json"] == "" {
		t.Error("expected ocr_cups_json to be set")
	}
}

func TestUploadMedicalOrder_DocumentEmptyURL(t *testing.T) {
	ocrSvc := services.NewOCRServiceForTest("http://unused")

	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(ocrSvc, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, documentMsg(""))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER (retry), got %s", result.NextState)
	}
}

func TestUploadMedicalOrder_ImageEmptyURL(t *testing.T) {
	ocrSvc := services.NewOCRServiceForTest("http://unused")

	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(ocrSvc, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, imageMsg(""))
	if err != nil {
		t.Fatal(err)
	}
	// Should stay in same state
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER (retry), got %s", result.NextState)
	}
}

func TestUploadMedicalOrder_ImageOCRError(t *testing.T) {
	// OCR server returns 500 to simulate OCR error
	ocrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("internal server error"))
	}))
	defer ocrSrv.Close()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	ocrSvc := services.NewOCRServiceForTest(ocrSrv.URL)

	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(ocrSvc, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, imageMsg(fileSrv.URL+"/order.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	// Should stay in same state with buttons
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER (retry), got %s", result.NextState)
	}
}

func TestUploadMedicalOrder_ImageNoCups(t *testing.T) {
	ocrResponse := `{"choices":[{"message":{"content":"{\"cups\":[],\"entity\":\"\",\"error\":\"\"}"}}]}`
	ocrSrv := newMockOCRServer(ocrResponse)
	defer ocrSrv.Close()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	ocrSvc := services.NewOCRServiceForTest(ocrSrv.URL)

	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(ocrSvc, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, imageMsg(fileSrv.URL+"/order.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	// No CUPS found -> stay in same state with buttons
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER (retry), got %s", result.NextState)
	}
}

func TestUploadMedicalOrder_StoresDocument(t *testing.T) {
	// OCR returns document "19262024" in the response
	ocrResponse := `{"choices":[{"message":{"content":"{\"cups\":[{\"cups_code\":\"890271\",\"cups_name\":\"EMG\",\"quantity\":1}],\"entity\":\"\",\"error\":\"\",\"documento\":\"19262024\"}"}}]}`
	ocrSrv := newMockOCRServer(ocrResponse)
	defer ocrSrv.Close()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	ocrSvc := services.NewOCRServiceForTest(ocrSrv.URL)

	m := sm.NewMachine()
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandler(ocrSvc, nil, nil))

	sess := testSess(sm.StateUploadMedicalOrder)
	result, err := m.Process(context.Background(), sess, imageMsg(fileSrv.URL+"/order.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateValidateOCR {
		t.Errorf("expected VALIDATE_OCR, got %s", result.NextState)
	}
	if result.UpdateCtx["ocr_document"] != "19262024" {
		t.Errorf("expected ocr_document=19262024, got %q", result.UpdateCtx["ocr_document"])
	}
}

// --- validateOCRHandler tests ---

func TestValidateOCR_EnrichesFromDB(t *testing.T) {
	procRepo := &mockProcedureRepo{
		findByCodeFn: func(ctx context.Context, code string) (*domain.Procedure, error) {
			if code == "890271" {
				return &domain.Procedure{ID: 1, Code: "890271", Name: "Electromiografia de 4 extremidades", IsActive: true}, nil
			}
			return nil, nil
		},
	}

	cups := []services.CUPSEntry{{Code: "890271", Name: "EMG", Quantity: 1}}
	cupsJSON, _ := json.Marshal(cups)

	m := sm.NewMachine()
	m.Register(sm.StateValidateOCR, validateOCRHandler(procRepo, nil, nil))

	sess := testSess(sm.StateValidateOCR)
	sess.Context["ocr_cups_json"] = string(cupsJSON)

	result, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateConfirmOCRResult {
		t.Errorf("expected CONFIRM_OCR_RESULT, got %s", result.NextState)
	}
	// Verify the name was enriched from DB
	var enriched []services.CUPSEntry
	if err := json.Unmarshal([]byte(result.UpdateCtx["ocr_cups_json"]), &enriched); err != nil {
		t.Fatalf("failed to unmarshal enriched cups: %v", err)
	}
	if len(enriched) != 1 || enriched[0].Name != "Electromiografia de 4 extremidades" {
		t.Errorf("expected enriched name='Electromiografia de 4 extremidades', got %q", enriched[0].Name)
	}
}

// TestValidateOCR_BloqueoSanitas_Escalates: paciente SANITAS (6) con un bloqueo (053105) en la orden
// —aunque venga con otro procedimiento agendable— NO lo agenda el bot: toda la orden se escala a agente.
func TestValidateOCR_BloqueoSanitas_Escalates(t *testing.T) {
	procRepo := &mockProcedureRepo{
		findByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
			return &domain.Procedure{ID: 1, Code: code, Name: "Proc " + code, IsActive: true}, nil
		},
	}
	cups := []services.CUPSEntry{
		{Code: "890271", Name: "EMG", Quantity: 1},     // agendable
		{Code: "053105", Name: "Bloqueo", Quantity: 1}, // bloqueo
	}
	cupsJSON, _ := json.Marshal(cups)

	m := sm.NewMachine()
	m.Register(sm.StateValidateOCR, validateOCRHandler(procRepo, nil, nil))

	sess := testSess(sm.StateValidateOCR)
	sess.Context["ocr_cups_json"] = string(cupsJSON)
	sess.Context["patient_contract"] = "6" // SANITAS MRC contributivo

	result, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateEscalateToAgent {
		t.Errorf("bloqueo SANITAS debía escalar a agente, got %s", result.NextState)
	}
}

// TestValidateOCR_BloqueoNonSanitas_NoEscalate: el mismo bloqueo para un paciente NO-SANITAS (particular)
// NO dispara la regla → el flujo continúa normal.
func TestValidateOCR_BloqueoNonSanitas_NoEscalate(t *testing.T) {
	procRepo := &mockProcedureRepo{
		findByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
			return &domain.Procedure{ID: 1, Code: code, Name: "Proc " + code, IsActive: true}, nil
		},
	}
	cups := []services.CUPSEntry{{Code: "053105", Name: "Bloqueo", Quantity: 1}}
	cupsJSON, _ := json.Marshal(cups)

	m := sm.NewMachine()
	m.Register(sm.StateValidateOCR, validateOCRHandler(procRepo, nil, nil))

	sess := testSess(sm.StateValidateOCR)
	sess.Context["ocr_cups_json"] = string(cupsJSON)
	sess.Context["patient_contract"] = "8" // PARTICULAR

	result, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState == sm.StateEscalateToAgent {
		t.Error("bloqueo NO-SANITAS no debía escalar por esta regla")
	}
}

func TestValidateOCR_DocumentMismatch_NoWarning(t *testing.T) {
	procRepo := &mockProcedureRepo{
		findByCodeFn: func(ctx context.Context, code string) (*domain.Procedure, error) {
			return &domain.Procedure{ID: 1, Code: code, Name: "Procedimiento Test", IsActive: true}, nil
		},
	}

	cups := []services.CUPSEntry{{Code: "890271", Name: "Test", Quantity: 1}}
	cupsJSON, _ := json.Marshal(cups)

	m := sm.NewMachine()
	m.Register(sm.StateValidateOCR, validateOCRHandler(procRepo, nil, nil))

	sess := testSess(sm.StateValidateOCR)
	sess.Context["ocr_cups_json"] = string(cupsJSON)
	sess.Context["ocr_document"] = "19262024"
	sess.Context["patient_document"] = "98765432"

	result, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateConfirmOCRResult {
		t.Errorf("expected CONFIRM_OCR_RESULT, got %s", result.NextState)
	}
	// Document mismatch warning was removed — OCR document is unreliable
	for _, msg := range result.Messages {
		if bm, ok := msg.(*sm.ButtonMessage); ok {
			if strings.Contains(bm.Text, "no coincide") {
				t.Error("document mismatch warning should not appear (feature removed)")
			}
		}
	}
}

func TestValidateOCR_DocumentMatch(t *testing.T) {
	procRepo := &mockProcedureRepo{
		findByCodeFn: func(ctx context.Context, code string) (*domain.Procedure, error) {
			return &domain.Procedure{ID: 1, Code: code, Name: "Procedimiento Test", IsActive: true}, nil
		},
	}

	cups := []services.CUPSEntry{{Code: "890271", Name: "Test", Quantity: 1}}
	cupsJSON, _ := json.Marshal(cups)

	m := sm.NewMachine()
	m.Register(sm.StateValidateOCR, validateOCRHandler(procRepo, nil, nil))

	sess := testSess(sm.StateValidateOCR)
	sess.Context["ocr_cups_json"] = string(cupsJSON)
	sess.Context["ocr_document"] = "19262024"
	sess.Context["patient_document"] = "19262024"

	result, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateConfirmOCRResult {
		t.Errorf("expected CONFIRM_OCR_RESULT, got %s", result.NextState)
	}
	// Check that NO warning about document mismatch appears
	for _, msg := range result.Messages {
		if bm, ok := msg.(*sm.ButtonMessage); ok {
			if strings.Contains(bm.Text, "no coincide") {
				t.Error("did not expect 'no coincide' warning when documents match")
			}
		}
	}
}

// --- ocrFailedHandler test ---

func TestOCRFailed_RedirectsToUpload(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateOCRFailed, ocrFailedHandler(nil, nil))

	sess := testSess(sm.StateOCRFailed)

	result, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateUploadMedicalOrder {
		t.Errorf("expected UPLOAD_MEDICAL_ORDER, got %s", result.NextState)
	}
}

// --- askManualCupsHandler search error test ---

func TestAskManualCups_SearchError(t *testing.T) {
	procRepo := &mockProcedureRepo{
		searchByNameFn: func(ctx context.Context, name string) ([]domain.Procedure, error) {
			return nil, fmt.Errorf("database timeout")
		},
	}

	m := sm.NewMachine()
	m.Register(sm.StateAskManualCups, askManualCupsHandler(procRepo))

	sess := testSess(sm.StateAskManualCups)
	result, err := m.Process(context.Background(), sess, textM("electro"))
	if err != nil {
		t.Fatal(err)
	}
	// Error -> stays in same state
	if result.NextState != sm.StateAskManualCups {
		t.Errorf("expected ASK_MANUAL_CUPS (retry), got %s", result.NextState)
	}
}

func TestConfirmOCRResult_PreservesSedation(t *testing.T) {
	cups := []services.CUPSEntry{
		{Code: "883210", Name: "RM cerebro bajo sedacion", Quantity: 1, IsSedated: true},
	}
	cupsJSON, _ := json.Marshal(cups)

	m := sm.NewMachine()
	m.Register(sm.StateConfirmOCRResult, confirmOCRResultHandler(&mockProcedureRepo{}, nil, nil))

	sess := testSess(sm.StateConfirmOCRResult)
	sess.Context["ocr_cups_json"] = string(cupsJSON)

	result, err := m.Process(context.Background(), sess, postbackM("ocr_correct"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateCheckSpecialCups {
		t.Errorf("expected CHECK_SPECIAL_CUPS, got %s", result.NextState)
	}
	// ocr_is_sedated should be propagated from the original OCR data
	if result.UpdateCtx["ocr_is_sedated"] != "1" {
		t.Errorf("expected ocr_is_sedated=1, got %q", result.UpdateCtx["ocr_is_sedated"])
	}
	// procedures_json should also have is_sedated preserved
	var groups []services.CUPSGroup
	if err := json.Unmarshal([]byte(result.UpdateCtx["procedures_json"]), &groups); err != nil {
		t.Fatalf("failed to unmarshal procedures_json: %v", err)
	}
	if len(groups) != 1 || len(groups[0].Cups) != 1 {
		t.Fatalf("expected 1 group with 1 cup")
	}
	if !groups[0].Cups[0].IsSedated {
		t.Error("expected IsSedated=true in procedures_json after GroupByService")
	}
}

// El motivo del fallo de lectura viaja a la sesión para que el agente sepa por qué no hay CUPS, y
// una lectura posterior exitosa lo borra.
func TestProcessOrderMedia_FailureKeepsCauseAndSuccessClearsIt(t *testing.T) {
	ctx := context.Background()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	failSrv := newMockOCRServer(`{"choices":[{"message":{"content":"{\"cups\":[],\"entity\":\"\",\"error\":\"imagen_borrosa\"}"}}]}`)
	defer failSrv.Close()
	res, err := processOrderMedia(ctx, testSess(sm.StateUploadMedicalOrder), services.NewOCRServiceForTest(failSrv.URL), nil, fileSrv.URL+"/p1.jpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.UpdateCtx[sm.CtxOCRFailureCause]; got != "imagen_borrosa" {
		t.Errorf("causa = %q, quería imagen_borrosa", got)
	}

	okSrv := newMockOCRServer(ocrCupsResponse("883141", "RM"))
	defer okSrv.Close()
	res, err = processOrderMedia(ctx, testSess(sm.StateUploadMedicalOrder), services.NewOCRServiceForTest(okSrv.URL), nil, fileSrv.URL+"/p1.jpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	cleared := false
	for _, k := range res.ClearCtx {
		cleared = cleared || k == sm.CtxOCRFailureCause
	}
	if !cleared {
		t.Errorf("el éxito debía borrar la causa: %v", res.ClearCtx)
	}
}

// Un procedimiento leído sin código sigue con su nombre a VALIDATE_OCR, que le asigna el código por
// nombre; si no puede, llega al agente con el nombre, que es lo único que hay.
func TestProcessOrderMedia_NoCodeKeepsUnreadNames(t *testing.T) {
	srv := newMockOCRServer(`{"choices":[{"message":{"content":"{\"cups\":[{\"cups_code\":\"\",\"cups_name\":\"RESONANCIA DE CEREBRO\",\"quantity\":1},{\"cups_code\":\"\",\"cups_name\":\"POTENCIALES\",\"quantity\":1}],\"entity\":\"\",\"error\":\"\"}"}}]}`)
	defer srv.Close()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	res, err := processOrderMedia(context.Background(), testSess(sm.StateUploadMedicalOrder), services.NewOCRServiceForTest(srv.URL), nil, fileSrv.URL+"/p1.jpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateValidateOCR {
		t.Fatalf("estado = %s", res.NextState)
	}
	var cups []services.CUPSEntry
	_ = json.Unmarshal([]byte(res.UpdateCtx["ocr_cups_json"]), &cups)
	res, _, _ = runValidate(t, cups, "", nil)
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("estado = %s", res.NextState)
	}
	if got := res.UpdateCtx[sm.CtxOCRUnreadNames]; got != "RESONANCIA DE CEREBRO; POTENCIALES" {
		t.Errorf("nombres sin código = %q", got)
	}
}

// La lectura exitosa borra lo que dejó una anterior que falló o venía sin código, y un no-code sin
// nombres no escribe la clave.
func TestProcessOrderMedia_SuccessClearsUnreadNamesAndNoCodeWithoutNamesWritesNone(t *testing.T) {
	ctx := context.Background()
	fileSrv := newMockFileServer()
	defer fileSrv.Close()

	okSrv := newMockOCRServer(ocrCupsResponse("883141", "RM"))
	defer okSrv.Close()
	res, err := processOrderMedia(ctx, testSess(sm.StateUploadMedicalOrder), services.NewOCRServiceForTest(okSrv.URL), nil, fileSrv.URL+"/p1.jpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasClear(res, sm.CtxOCRUnreadNames) {
		t.Errorf("el éxito debía borrar los nombres sin código: %v", res.ClearCtx)
	}

	noNameSrv := newMockOCRServer(ocrCupsResponse("", ""))
	defer noNameSrv.Close()
	res, err = processOrderMedia(ctx, testSess(sm.StateUploadMedicalOrder), services.NewOCRServiceForTest(noNameSrv.URL), nil, fileSrv.URL+"/p1.jpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, wrote := res.UpdateCtx[sm.CtxOCRUnreadNames]; wrote {
		t.Error("sin nombres no se escribe CtxOCRUnreadNames")
	}
	if !hasClear(res, sm.CtxOCRUnreadNames) {
		t.Error("sin nombres se borra lo que hubiera de una lectura anterior")
	}
}

// has_order_no ata el id de la entrada de lista de espera al caso, solo si se creó.
func TestAskMedicalOrder_NoOrderWritesWaitingListID(t *testing.T) {
	ctx := context.Background()
	run := func(createErr error) (*sm.StateResult, string) {
		var createdID string
		repo := &testutil.MockWaitingListCreator{CreateFn: func(_ context.Context, e *domain.WaitingListEntry) error {
			createdID = e.ID
			return createErr
		}}
		sess := testSess(sm.StateAskMedicalOrder)
		sess.SetContext("entity_category", "PARTICULAR")
		sess.SetContext("_prompted_has_order", "1")
		res, err := askMedicalOrderHandler(repo, nil, nil, nil)(ctx, sess, postbackM("has_order_no"))
		if err != nil {
			t.Fatal(err)
		}
		return res, createdID
	}

	res, id := run(nil)
	if id == "" || res.UpdateCtx[sm.CtxEscalationWaitingListID] != id {
		t.Errorf("lista_espera = %q, quería %q", res.UpdateCtx[sm.CtxEscalationWaitingListID], id)
	}
	res, _ = run(fmt.Errorf("db caída"))
	if _, wrote := res.UpdateCtx[sm.CtxEscalationWaitingListID]; wrote {
		t.Error("si la entrada no se creó no se escribe el id")
	}
}

// buttonPayloads devuelve los payloads de los botones del primer mensaje con botones.
func buttonPayloads(buttons []sm.Button) []string {
	out := make([]string, 0, len(buttons))
	for _, b := range buttons {
		out = append(out, b.Payload)
	}
	return out
}

// En Néctar la presencia de Bird no decide: el botón sale si la conversación tiene asesores.
func TestOCRRetryButtons_NectarUsesConversationAvailability(t *testing.T) {
	client := bird.NewClientForTest("http://127.0.0.1:1") // Bird inalcanzable: su presencia diría «no hay»
	client.SetNectar(&fakeNectarBridge{})

	got := buttonPayloads(ocrRetryButtons(client, nectarSession(false), nil))
	if len(got) != 2 || got[1] != "escalate_agent" {
		t.Fatalf("con Néctar disponible el botón de agente tiene que salir: %v", got)
	}

	client.SetNectar(&fakeNectarBridge{unavailable: true})
	got = buttonPayloads(ocrRetryButtons(client, nectarSession(false), nil))
	if len(got) != 1 || got[0] != "retry_photo" {
		t.Fatalf("con Néctar no disponible solo queda reintentar: %v", got)
	}
}

func TestUploadNonMedia_NectarUsesConversationAvailability(t *testing.T) {
	client := bird.NewClientForTest("http://127.0.0.1:1")
	client.SetNectar(&fakeNectarBridge{})
	sess := nectarSession(false)
	sess.CurrentState = sm.StateUploadMedicalOrder
	res, err := uploadNonMedia(sess, client, postbackM("escalate_agent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("con Néctar disponible escala; NextState = %s", res.NextState)
	}
}

// Para un teléfono E.164 la disponibilidad sigue siendo la presencia de Bird, igual que antes.
func TestOCRRetryButtons_BirdUnchanged(t *testing.T) {
	agents := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if agents {
			_, _ = w.Write([]byte(`{"results":[{"id":"agent-1"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer srv.Close()
	client := bird.NewClientForTest(srv.URL)
	client.SetNectar(&fakeNectarBridge{unavailable: true}) // Néctar no debe consultarse

	got := buttonPayloads(ocrRetryButtons(client, testSess(sm.StateUploadMedicalOrder), nil))
	if len(got) != 2 || got[1] != "escalate_agent" {
		t.Fatalf("Bird con asesores: botón de agente; got %v", got)
	}
	agents = false
	got = buttonPayloads(ocrRetryButtons(client, testSess(sm.StateUploadMedicalOrder), nil))
	if len(got) != 1 {
		t.Fatalf("Bird sin asesores: solo reintentar; got %v", got)
	}
}

// Agotar reintentos en la pregunta «¿tienes orden?» conserva el aviso, no repite la pregunta.
func TestAskMedicalOrderParticular_NectarExhaustedRetriesKeepsNotice(t *testing.T) {
	sess := testSess(sm.StateAskMedicalOrder)
	sess.PhoneNumber = "nectar:12"
	sess.SetContext("entity_category", "PARTICULAR")
	sess.SetContext("_prompted_has_order", "1")
	sess.RetryCount = 2
	res, err := askMedicalOrderHandler(&testutil.MockWaitingListCreator{}, nil, nil, nil)(context.Background(), sess, textM("hola"))
	if err != nil {
		t.Fatal(err)
	}
	assertOnlyEscalationNotice(t, res)
}

func TestAskMedicalOrderParticular_BirdExhaustedRetriesKeepsNotice(t *testing.T) {
	sess := testSess(sm.StateAskMedicalOrder)
	sess.SetContext("entity_category", "PARTICULAR")
	sess.SetContext("_prompted_has_order", "1")
	sess.RetryCount = 2
	res, err := askMedicalOrderHandler(&testutil.MockWaitingListCreator{}, nil, nil, nil)(context.Background(), sess, textM("hola"))
	if err != nil {
		t.Fatal(err)
	}
	assertOnlyEscalationNotice(t, res)
}

// E1-M3: el evento procedure_not_found no guarda en crudo un documento o teléfono escrito en la
// búsqueda (7 o más dígitos), pero deja a la vista un CUPS de 6 dígitos con su sufijo.
func TestAskManualCups_NotFoundEventMasksLongDigitRuns(t *testing.T) {
	cases := []struct{ in, want string }{
		{"resonancia 1000000689", "resonancia ***89"},
		{"891901-72", "891901-72"},
		{"890274", "890274"},
	}
	for _, c := range cases {
		m := sm.NewMachine()
		m.Register(sm.StateAskManualCups, askManualCupsHandler(&mockProcedureRepo{}))
		sess := testSess(sm.StateAskManualCups)
		msg := bird.InboundMessage{ID: "msg-1", Phone: "+573001234567", MessageType: "text", Text: c.in}
		result, err := m.Process(context.Background(), sess, msg)
		if err != nil {
			t.Fatal(err)
		}
		var got interface{}
		for _, ev := range result.Events {
			if ev.Type == "procedure_not_found" {
				got = ev.Data["query"]
			}
		}
		if got != c.want {
			t.Errorf("query de %q = %v, want %q", c.in, got, c.want)
		}
	}
}

// runValidateOCRCaptured corre VALIDATE_OCR con un catálogo {código: activo} y captura los eventos.
func runValidateOCRCaptured(t *testing.T, catalog map[string]bool, cups []services.CUPSEntry) (*sm.StateResult, *observability.CaptureSink) {
	t.Helper()
	repo := &mockProcedureRepo{findByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
		active, ok := catalog[code]
		if !ok {
			return nil, nil
		}
		return &domain.Procedure{ID: 1, Code: code, Name: "Proc " + code, IsActive: active}, nil
	}}
	raw, _ := json.Marshal(cups)
	sess := testSess(sm.StateValidateOCR)
	sess.Context["ocr_cups_json"] = string(raw)
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	res, err := validateOCRHandler(repo, nil, nil)(context.Background(), sess, textM(""))
	stop()
	if err != nil {
		t.Fatal(err)
	}
	return res, sink
}

func TestValidateOCR_ConcatenatedModifierActiveBaseIsStripped(t *testing.T) {
	res, sink := runValidateOCRCaptured(t, map[string]bool{"890364": true},
		[]services.CUPSEntry{{Code: "8903640100", Name: "CONSULTA", Quantity: 3}})
	if res.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("esperaba CONFIRM_OCR_RESULT, got %s %v", res.NextState, res.UpdateCtx)
	}
	var out []services.CUPSEntry
	if err := json.Unmarshal([]byte(res.UpdateCtx["ocr_cups_json"]), &out); err != nil || len(out) != 1 {
		t.Fatalf("cups: %v %v", out, err)
	}
	if out[0].Code != "890364" || out[0].Quantity != 3 {
		t.Errorf("código base y misma cantidad: %+v", out[0])
	}
	ev := sink.FindStep("agendar", "cups_modificador_quitado")
	if ev == nil || ev.Attrs["leido"] != "8903640100" || ev.Attrs["base"] != "890364" {
		t.Errorf("evento cups_modificador_quitado: %+v", ev)
	}
}

func TestValidateOCR_ConcatenatedModifierInactiveOrMissingBaseStaysDiscarded(t *testing.T) {
	for name, catalog := range map[string]map[string]bool{"inactivo": {"890364": false}, "inexistente": {}} {
		res, sink := runValidateOCRCaptured(t, catalog,
			[]services.CUPSEntry{{Code: "8903640100", Name: "CONSULTA", Quantity: 1}})
		if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonNoValidCups {
			t.Errorf("%s: se descarta como antes: %s / %q", name, res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
		}
		if sink.FindStep("agendar", "cups_modificador_quitado") != nil {
			t.Errorf("%s: no debe emitir el evento", name)
		}
	}
}

func TestValidateOCR_NoValidCupsNoteListsSkippedAndUnreadNames(t *testing.T) {
	res, _ := runValidateOCRCaptured(t, map[string]bool{"890364": false},
		[]services.CUPSEntry{{Code: "890364", Name: "CONSULTA", Quantity: 1}})
	if res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonNoValidCups {
		t.Fatalf("motivo: %q", res.UpdateCtx[sm.CtxEscalationReason])
	}
	if note := res.UpdateCtx["escalation_note"]; !strings.Contains(note, "Códigos omitidos: 890364") {
		t.Errorf("nota con los códigos omitidos: %q", note)
	}
	if got := firstText(t, res); got != orderNoValidCupsEscalationText+" "+orderNoValidCupsPromise {
		t.Errorf("texto: %q", got)
	}
}

func TestValidateOCR_ConcatenatedModifierDuplicatingBaseIsDoubt(t *testing.T) {
	res, sink := runValidateOCRCaptured(t, map[string]bool{"890364": true},
		[]services.CUPSEntry{{Code: "890364", Name: "CONSULTA", Quantity: 1}, {Code: "8903640100", Name: "CONSULTA", Quantity: 2}})
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonCupsPossibleMisread {
		t.Fatalf("la base repetida es duda: %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	// La base no se aplica (queda en duda): sin evento cups_modificador_quitado.
	if ev := sink.FindStep("agendar", "cups_modificador_quitado"); ev != nil {
		t.Errorf("no debe emitir cups_modificador_quitado si la base queda en duda: %+v", ev)
	}
	if got := firstText(t, res); got != orderUnprocessableEscalationText+" "+orderUnprocessablePromise {
		t.Errorf("la duda conserva el texto neutral: %q", got)
	}
}

// TestSelectWaitingList_TypedTextIsValidated (E5): un texto que no es una opción mostrada ya no se
// toma como id de una entrada; el número de fila elige esa entrada y lo demás repite la lista.
func TestSelectWaitingList_TypedTextIsValidated(t *testing.T) {
	entries := []domain.WaitingListEntry{
		{ID: "41", CupsName: "RADIOGRAFIA DE ORBITAS", CreatedAt: time.Now()},
		{ID: "42", CupsName: "RESONANCIA DE CEREBRO", CreatedAt: time.Now()},
	}
	var looked []string
	repo := &testutil.MockWaitingListCreator{
		GetActiveByPatientFn: func(context.Context, string) ([]domain.WaitingListEntry, error) { return entries, nil },
		FindByIDFn: func(_ context.Context, id string) (*domain.WaitingListEntry, error) {
			looked = append(looked, id)
			for i := range entries {
				if entries[i].ID == id {
					return &entries[i], nil
				}
			}
			return nil, nil
		},
	}
	shown := buildWaitingListSelection(entries).UpdateCtx[ctxWaitingListShown]
	newSess := func() *session.Session {
		s := testSess(sm.StateSelectWaitingList)
		s.Context["patient_id"] = "PAT001"
		s.Context[ctxWaitingListShown] = shown
		return s
	}
	h := selectWaitingListHandler(repo)

	t.Run("número de fila elige esa entrada", func(t *testing.T) {
		res, err := h(context.Background(), newSess(), textM("2"))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != sm.StateSearchSlots || res.UpdateCtx["waiting_list_entry_id"] != "42" {
			t.Errorf("NextState=%q entry=%q", res.NextState, res.UpdateCtx["waiting_list_entry_id"])
		}
	})
	t.Run("la fila siguiente es la cita nueva", func(t *testing.T) {
		res, err := h(context.Background(), newSess(), textM("3"))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != sm.StateAskMedicalOrder {
			t.Errorf("NextState=%q", res.NextState)
		}
	})
	t.Run("texto inválido repite la lista y cuenta el reintento", func(t *testing.T) {
		looked = nil
		sess := newSess()
		res, err := h(context.Background(), sess, textM("99"))
		if err != nil {
			t.Fatal(err)
		}
		if len(looked) != 0 {
			t.Errorf("el texto se buscó como id de entrada: %v", looked)
		}
		if res.NextState != sm.StateSelectWaitingList || sess.RetryCount != 1 {
			t.Fatalf("NextState=%q RetryCount=%d", res.NextState, sess.RetryCount)
		}
		if len(res.Messages) != 1 {
			t.Fatalf("se esperaba solo la lista, hay %d mensajes", len(res.Messages))
		}
		if _, ok := res.Messages[0].(*sm.ListMessage); !ok {
			t.Errorf("se esperaba la lista, llegó %#v", res.Messages[0])
		}
		sess.RetryCount = 50
		res, err = h(context.Background(), sess, textM("hola"))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != sm.StateEscalateToAgent || !hasEscalationNotice(res) {
			t.Errorf("al agotar reintentos se esperaba escalar con aviso; NextState=%q", res.NextState)
		}
	})
	t.Run("postback que no se mostró repite la lista", func(t *testing.T) {
		looked = nil
		res, err := h(context.Background(), newSess(), postbackM("99"))
		if err != nil {
			t.Fatal(err)
		}
		if len(looked) != 0 || res.NextState != sm.StateSelectWaitingList {
			t.Errorf("NextState=%q looked=%v", res.NextState, looked)
		}
	})
}

// eegCatalog: 891401 inactivo y una resonancia activa.
var eegCatalog = []domain.Procedure{
	{ID: 3, Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO", IsActive: true},
	{ID: 10, Code: "891401", Name: "ELECTROENCEFALOGRAMA CONVENCIONAL", IsActive: false},
	{ID: 11, Code: "891402", Name: "ELECTROENCEFALOGRAMA DIGITAL", IsActive: true},
	{ID: 12, Code: "891704", Name: "POLISOMNOGRAFIA", IsActive: true},
}

// Review Focus 1: un especial inactivo no se omite ni pasa por la segunda lectura; sigue con la orden.
func TestValidateOCR_InactiveSpecialIsKeptNotSkipped(t *testing.T) {
	reader := &fakeCupsReader{code: "883101"}
	res, _, _ := runValidateWith(t, eegCatalog, []services.CUPSEntry{
		{Code: "891401", Name: "ELECTROENCEFALOGRAMA", Quantity: 1},
		{Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO", Quantity: 1},
	}, testOrderURL, reader)
	if res.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("esperaba CONFIRM_OCR_RESULT, got %s %v", res.NextState, res.UpdateCtx)
	}
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"891401", "883101"}) {
		t.Errorf("códigos: %v", got)
	}
	if res.UpdateCtx["ocr_skipped_count"] != "0" {
		t.Errorf("nada omitido: %q", res.UpdateCtx["ocr_skipped_count"])
	}
	if reader.calls != 0 || reader.choiceCalls != 0 {
		t.Errorf("sin llamadas al modelo: lectura=%d elección=%d", reader.calls, reader.choiceCalls)
	}
}

func TestValidateOCR_UnknownSpecialSkipsResolver(t *testing.T) {
	reader := &fakeCupsReader{code: "891402"}
	res, _, _ := runValidateWith(t, eegCatalog, []services.CUPSEntry{
		{Code: "891402PED", Name: "ELECTROENCEFALOGRAMA PEDIATRICO", Quantity: 1},
	}, testOrderURL, reader)
	if res.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("esperaba CONFIRM_OCR_RESULT, got %s %v", res.NextState, res.UpdateCtx)
	}
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"891402"}) {
		t.Errorf("códigos: %v", got)
	}
	if reader.calls != 0 || reader.choiceCalls != 0 {
		t.Errorf("sin llamadas al modelo: lectura=%d elección=%d", reader.calls, reader.choiceCalls)
	}
}

func TestValidateOCR_TwoSpecials_Escalates(t *testing.T) {
	res, _, _ := runValidateWith(t, eegCatalog, []services.CUPSEntry{
		{Code: "891402", Name: "ELECTROENCEFALOGRAMA DIGITAL", Quantity: 1},
		{Code: "891704", Name: "POLISOMNOGRAFIA", Quantity: 1},
	}, "", nil)
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSpecialStudiesMultiple {
		t.Fatalf("esperaba escalación estudios_especiales_varios: %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	note := res.UpdateCtx["escalation_note"]
	if !strings.Contains(note, "891402") || !strings.Contains(note, "891704") {
		t.Errorf("nota con los dos códigos: %q", note)
	}
	if got := firstText(t, res); !strings.HasPrefix(got, specialStudiesEscalationText) {
		t.Errorf("texto: %q", got)
	}
}

// El mismo especial con y sin sufijo es UN especial: no escala por «varios».
func TestValidateOCR_SameSpecialBaseTwice_NotMultiple(t *testing.T) {
	catalog := append(slices.Clone(eegCatalog), domain.Procedure{ID: 13, Code: "891402-1", Name: "EEG DIGITAL 1", IsActive: true})
	res, _, _ := runValidateWith(t, catalog, []services.CUPSEntry{
		{Code: "891402", Name: "ELECTROENCEFALOGRAMA DIGITAL", Quantity: 1},
		{Code: "891402-1", Name: "EEG DIGITAL 1", Quantity: 1},
	}, "", nil)
	if res.UpdateCtx[sm.CtxEscalationReason] == sm.EscalationReasonSpecialStudiesMultiple {
		t.Errorf("891402 y 891402-1 son un solo especial")
	}
	// Los dos son el mismo EEG (891402) dos veces: como un EEG con cantidad 2, lo ve un asesor.
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonEEGQuantity {
		t.Errorf("esperaba eeg_cantidad: %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
}

func TestValidateOCR_EEGQuantityOver1_Escalates(t *testing.T) {
	res, _, _ := runValidateWith(t, eegCatalog, []services.CUPSEntry{
		{Code: "891402", Name: "ELECTROENCEFALOGRAMA DIGITAL", Quantity: 2},
	}, "", nil)
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonEEGQuantity {
		t.Fatalf("esperaba escalación eeg_cantidad: %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	if note := res.UpdateCtx["escalation_note"]; !strings.Contains(note, "891402") {
		t.Errorf("nota con el código: %q", note)
	}
	if got := firstText(t, res); !strings.HasPrefix(got, specialStudiesEscalationText) {
		t.Errorf("texto: %q", got)
	}
}

// Una lectura sin procedimientos deja en el evento qué archivo era, para poder saber por qué salió vacía.
func TestProcessOrderMedia_EmptyReadingSaysWhichFile(t *testing.T) {
	fileSrv := newMockFileServer()
	defer fileSrv.Close()
	ocrSrv := newMockOCRServer(`{"choices":[{"message":{"content":"{\"cups\":[]}"}}]}`)
	defer ocrSrv.Close()

	res, err := processOrderMedia(context.Background(), testSess(sm.StateUploadMedicalOrder), services.NewOCRServiceForTest(ocrSrv.URL), nil, fileSrv.URL+"/p1.jpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range res.Events {
		if e.Type == "ocr_failed" {
			fileType, _ := e.Data["file_type"].(string)
			size, _ := e.Data["file_bytes"].(int)
			if !strings.HasPrefix(fileType, "image/") || size == 0 {
				t.Errorf("evento = %v", e.Data)
			}
			return
		}
	}
	t.Error("falta el evento ocr_failed")
}
