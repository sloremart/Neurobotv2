package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// specialCatalog es un catálogo donde toda fila está activa (con médico) y solo las bases de
// withCheckbox tienen la casilla agenda_bot. Anota cada código que se lee.
func specialCatalog(withCheckbox ...string) (*testutil.MockProcedureRepo, *[]string) {
	var reads []string
	return &testutil.MockProcedureRepo{
		FindByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
			reads = append(reads, code)
			return &domain.Procedure{Code: code, IsActive: true, BotSchedules: slices.Contains(withCheckbox, code)}, nil
		},
	}, &reads
}

// specialSess es una sesión con un solo grupo cuyo único CUPS es code.
func specialSess(state, code string) *session.Session {
	sess := testSess(state)
	sess.Context["cups_code"] = code
	sess.Context["cups_name"] = "ESTUDIO ESPECIAL"
	raw, _ := json.Marshal([]services.CUPSGroup{{Cups: []services.CUPSEntry{{Code: code, Name: "ESTUDIO ESPECIAL", Quantity: 1}}, Espacios: 1}})
	sess.Context["procedures_json"] = string(raw)
	sess.Context["current_procedure_idx"] = "0"
	return sess
}

func TestCheckSpecialCups_BookableEEG_Proceeds(t *testing.T) {
	for _, code := range []string{"891402", "891401", "891402PED", "891402-1"} {
		t.Run(code, func(t *testing.T) {
			repo, _ := specialCatalog("891402", "891401")
			res, err := checkSpecialCupsHandler(repo)(context.Background(), specialSess(sm.StateCheckSpecialCups, code), textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != sm.StateAskContrasted {
				t.Fatalf("un EEG con la casilla sigue como cualquier CUPS: got %s", res.NextState)
			}
		})
	}
}

func TestCheckSpecialCups_SpecialNotBookable_Escalates(t *testing.T) {
	// La casilla está puesta en el sueño y el video: el sueño, y el video de varios días o sin horas, igual van al asesor.
	for _, code := range []string{"891402-1", "891402PED", "891704", "891901-24", "891901", "891401"} {
		t.Run(code, func(t *testing.T) {
			repo, _ := specialCatalog("891704", "891901")
			res, err := checkSpecialCupsHandler(repo)(context.Background(), specialSess(sm.StateCheckSpecialCups, code), textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != sm.StateEscalateToAgent {
				t.Fatalf("debía ir al asesor: got %s", res.NextState)
			}
			if got := res.UpdateCtx[sm.CtxEscalationReason]; got != sm.EscalationReasonSleepStudy {
				t.Fatalf("motivo: got %q", got)
			}
			want := "Los *estudios del sueño* requieren una coordinación especial. Te comunicaremos con un agente para programar tu cita."
			if got := firstText(t, res); got != want {
				t.Fatalf("texto:\n got %q\nwant %q", got, want)
			}
		})
	}
}

// Sin repositorio (arranques de prueba, menús del asistente) un especial no se agenda: falla cerrado.
func TestCheckSpecialCups_NilRepo_FailsClosed(t *testing.T) {
	res, err := checkSpecialCupsHandler(nil)(context.Background(), specialSess(sm.StateCheckSpecialCups, "891402"), textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("got %s", res.NextState)
	}
}

const specialRescheduleText = "Para cambiar la cita de este estudio te comunicamos con un asesor."

func assertSpecialRescheduleEscalation(t *testing.T, res *sm.StateResult) {
	t.Helper()
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("debía ir al asesor: got %s", res.NextState)
	}
	if got := res.UpdateCtx[sm.CtxEscalationReason]; got != sm.EscalationReasonSleepStudy {
		t.Fatalf("motivo: got %q", got)
	}
	if got := firstText(t, res); got != specialRescheduleText {
		t.Fatalf("texto: got %q", got)
	}
}

// Review Focus 2: las cuatro entradas a reprogramar caen en SEARCH_SLOTS con reschedule_appt_id.
// slotSvc es nil: si buscara cupos, la prueba entraría en pánico.
func TestSearchSlots_RescheduleOfBlockedSpecial_Escalates(t *testing.T) {
	repo, _ := specialCatalog("891704") // el sueño con casilla tampoco lo agenda el bot
	sess := specialSess(sm.StateSearchSlots, "891704")
	sess.Context["reschedule_appt_id"] = "APT-9"
	res, err := searchSlotsHandler(nil, nil, repo, nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	assertSpecialRescheduleEscalation(t, res)
}

func TestSearchSlots_FromWaitingListBlockedSpecial_Escalates(t *testing.T) {
	repo, _ := specialCatalog()
	sess := specialSess(sm.StateSearchSlots, "891402")
	sess.Context["from_waiting_list"] = "1"
	res, err := searchSlotsHandler(nil, nil, repo, nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	// Quien llega de la lista de espera no tiene una cita que cambiar: el texto es el de agendar.
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSleepStudy {
		t.Fatalf("got %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	if got, want := firstText(t, res), "Para agendar este estudio te comunicamos con un asesor."; got != want {
		t.Fatalf("texto:\n got %q\nwant %q", got, want)
	}
	if note := res.UpdateCtx["escalation_note"]; !strings.Contains(note, "Lista de espera de estudio especial") {
		t.Fatalf("nota: %q", note)
	}
}

// Una primera cita que llegara a SEARCH_SLOTS sin pasar por CHECK_SPECIAL_CUPS: el texto de siempre.
func TestSearchSlots_FirstBookingBlockedSpecial_Escalates(t *testing.T) {
	repo, _ := specialCatalog()
	res, err := searchSlotsHandler(nil, nil, repo, nil, nil)(context.Background(), specialSess(sm.StateSearchSlots, "891901"), textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent || !strings.Contains(firstText(t, res), "estudios del sueño") {
		t.Fatalf("got %s %#v", res.NextState, res.Messages)
	}
}

func TestCreateAppointment_BlockedSpecial_NotSaved(t *testing.T) {
	created := 0
	apptRepo := &testutil.MockAppointmentRepo{
		CreateFn: func(context.Context, domain.CreateAppointmentInput) (*domain.Appointment, error) {
			created++
			return &domain.Appointment{ID: "100"}, nil
		},
	}
	repo, _ := specialCatalog()
	h := createAppointmentHandler(services.NewAppointmentService(apptRepo, nil), nil, nil, repo, &testutil.MockWaitingListCreator{}, nil)

	for _, flow := range []string{"agendar", "reprogramar"} {
		t.Run(flow, func(t *testing.T) {
			slots := sampleSlots()
			sess := specialSess(sm.StateCreateAppointment, "891704")
			sess.Context["available_slots_json"] = slotsJSON(slots)
			sess.Context["selected_slot_id"] = slotKey(&slots[0])
			sess.Context["patient_id"] = "PAT001"
			sess.Context["espacios"] = "1"
			if flow == "reprogramar" {
				sess.Context["reschedule_appt_id"] = "APT-9"
			}
			res, err := h(context.Background(), sess, textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != sm.StateEscalateToAgent {
				t.Fatalf("debía ir al asesor: got %s", res.NextState)
			}
			if created != 0 {
				t.Fatal("un especial no permitido no se graba")
			}
		})
	}
}

// Un EEG con la casilla sí se graba.
func TestCreateAppointment_BookableEEG_Saved(t *testing.T) {
	apptRepo := &testutil.MockAppointmentRepo{
		CreateFn: func(context.Context, domain.CreateAppointmentInput) (*domain.Appointment, error) {
			return &domain.Appointment{ID: "100"}, nil
		},
	}
	repo, _ := specialCatalog("891402")
	h := createAppointmentHandler(services.NewAppointmentService(apptRepo, nil), nil, nil, repo, &testutil.MockWaitingListCreator{}, nil)
	slots := sampleSlots()
	sess := specialSess(sm.StateCreateAppointment, "891402")
	sess.Context["available_slots_json"] = slotsJSON(slots)
	sess.Context["selected_slot_id"] = slotKey(&slots[0])
	sess.Context["patient_id"] = "PAT001"
	sess.Context["espacios"] = "1"
	sess.Context["total_procedures"] = "1"
	res, err := h(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateBookingSuccess {
		t.Fatalf("got %s", res.NextState)
	}
}

// El resumen al asesor (Bird y Néctar) dice que es una reprogramación de un estudio especial, con el
// código y la cita; la nota de Bird con los comandos también.
func TestEscalationSummary_RescheduleSpecial(t *testing.T) {
	repo, _ := specialCatalog()
	sess := specialSess(sm.StateSearchSlots, "891704")
	sess.Context["reschedule_appt_id"] = "APT-9"
	res, err := searchSlotsHandler(nil, nil, repo, nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range res.UpdateCtx {
		sess.Context[k] = v
	}
	sess.Context["pre_escalation_state"] = sm.StateSearchSlots

	summary := buildAgentSummary(sess, "891704", "equipo")
	for _, want := range []string{"Reprogramación de estudio especial", "891704", "APT-9"} {
		if !strings.Contains(summary, want) {
			t.Errorf("el resumen no dice %q:\n%s", want, summary)
		}
	}
	commands := buildAgentCommands(sess, "891704")
	for _, want := range []string{"Reprogramacion de estudio especial", "891704", "APT-9"} {
		if !strings.Contains(commands, want) {
			t.Errorf("los comandos no dicen %q:\n%s", want, commands)
		}
	}
}

// Si la escalación de la reprogramación de un especial no llega a un asesor, el trámite se suelta:
// si el paciente agenda otra cosa, la cita original no se cancela.
func TestEscalationDiverted_SpecialRescheduleDropsTramite(t *testing.T) {
	for _, state := range []string{sm.StateSearchSlots, sm.StateCreateAppointment} {
		r := escalationDiverted(state, sm.EscalationReasonSleepStudy, sm.NewResult(sm.StateMainMenu))
		if !slices.Contains(r.ClearCtx, "reschedule_appt_id") {
			t.Errorf("%s: el trámite debía soltarse; ClearCtx=%v", state, r.ClearCtx)
		}
	}
	r := escalationDiverted(sm.StateSearchSlots, sm.EscalationReasonSanitasBlock, sm.NewResult(sm.StateMainMenu))
	if slices.Contains(r.ClearCtx, "reschedule_appt_id") {
		t.Error("otro motivo desde SEARCH_SLOTS sigue como hoy")
	}
}

// Un EEG leído con sufijo o letras se valida y se queda con su código base (y el nombre de la fila base,
// como cualquier código activo), aunque exista una fila -1 activa.
func TestValidateOCR_EEGVariantNormalizedToBase(t *testing.T) {
	catalog := append(slices.Clone(eegCatalog), domain.Procedure{ID: 13, Code: "891402-1", Name: "EEG DIGITAL 1", IsActive: true})
	for _, code := range []string{"891402-1", "891402PED"} {
		t.Run(code, func(t *testing.T) {
			res, _, _ := runValidateWith(t, catalog, []services.CUPSEntry{
				{Code: code, Name: "ELECTROENCEFALOGRAMA PEDIATRICO", Quantity: 1},
			}, "", nil)
			if res.NextState != sm.StateConfirmOCRResult {
				t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
			}
			var cups []services.CUPSEntry
			if err := json.Unmarshal([]byte(res.UpdateCtx["ocr_cups_json"]), &cups); err != nil {
				t.Fatal(err)
			}
			if len(cups) != 1 || cups[0].Code != "891402" || cups[0].Name != "ELECTROENCEFALOGRAMA DIGITAL" {
				t.Fatalf("cups: %+v", cups)
			}
		})
	}
}

// La cita de un EEG con sufijo o letras (p. ej. una reprogramación de una cita de asesor con -1) se
// graba con el código base y el asunto de la fila base.
func TestCreateAppointment_EEGVariantSavedWithBase(t *testing.T) {
	for _, code := range []string{"891402-1", "891402PED"} {
		t.Run(code, func(t *testing.T) {
			var got domain.CreateAppointmentInput
			apptRepo := &testutil.MockAppointmentRepo{
				CreateFn: func(_ context.Context, in domain.CreateAppointmentInput) (*domain.Appointment, error) {
					got = in
					return &domain.Appointment{ID: "100"}, nil
				},
			}
			repo, _ := specialCatalog("891402")
			repo.FindSubjectTypeForCupsFn = func(_ context.Context, c string) (int, error) {
				switch c {
				case "891402":
					return 14, nil
				case "891402-1":
					return 99, nil
				}
				return 0, nil
			}
			h := createAppointmentHandler(services.NewAppointmentService(apptRepo, nil), nil, nil, repo, &testutil.MockWaitingListCreator{}, nil)
			slots := sampleSlots()
			sess := specialSess(sm.StateCreateAppointment, code)
			sess.Context["available_slots_json"] = slotsJSON(slots)
			sess.Context["selected_slot_id"] = slotKey(&slots[0])
			sess.Context["patient_id"] = "PAT001"
			sess.Context["espacios"] = "1"
			sess.Context["total_procedures"] = "1"
			res, err := h(context.Background(), sess, textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != sm.StateBookingSuccess {
				t.Fatalf("got %s", res.NextState)
			}
			if len(got.Procedures) != 1 || got.Procedures[0].CupCode != "891402" || got.SubjectType != 14 {
				t.Fatalf("procedimientos=%+v asunto=%d", got.Procedures, got.SubjectType)
			}
		})
	}
}

// Un EEG con sedación no lo agenda el bot (iría a SOPORTE SEDACIÓN, asunto 17): aunque tenga la casilla,
// va al asesor con el texto de los especiales, ya venga la sedación de la orden o del paciente.
func TestCheckSpecialCups_BookableEEGWithSedation_Escalates(t *testing.T) {
	repo, _ := specialCatalog("891402")
	sess := specialSess(sm.StateCheckSpecialCups, "891402")
	sess.Context["ocr_is_sedated"] = "1"
	res, err := checkSpecialCupsHandler(repo)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSleepStudy {
		t.Fatalf("got %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	want := "Los *estudios del sueño* requieren una coordinación especial. Te comunicaremos con un agente para programar tu cita."
	if got := firstText(t, res); got != want {
		t.Fatalf("texto: %q", got)
	}
}

func TestSearchSlots_BookableEEGWithSedation_Escalates(t *testing.T) {
	repo, _ := specialCatalog("891402")
	sess := specialSess(sm.StateSearchSlots, "891402")
	sess.Context["is_sedated"] = "1"
	res, err := searchSlotsHandler(nil, nil, repo, nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSleepStudy {
		t.Fatalf("got %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	if !strings.Contains(firstText(t, res), "estudios del sueño") {
		t.Fatalf("texto: %q", firstText(t, res))
	}
}

// Sin sedación el mismo EEG sigue; la sedación de un CUPS que no es especial no cambia nada aquí.
func TestCheckSpecialCups_SedationOnlyMattersForEEG(t *testing.T) {
	repo, _ := specialCatalog("891402")
	sess := specialSess(sm.StateCheckSpecialCups, "883101")
	sess.Context["ocr_is_sedated"] = "1"
	res, err := checkSpecialCupsHandler(repo)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateAskContrasted {
		t.Fatalf("got %s", res.NextState)
	}
}

// Medición previa a que el bot agende videos: VALIDATE_OCR registra de dónde sale la duración, leída antes
// de que el nombre de la orden se cambie por el del catálogo. Lo que escribe un asesor (sin nombre) no es
// una orden leída y no se mide.
func TestValidateOCR_VideoHoursEvent(t *testing.T) {
	cases := []struct {
		name       string
		cup        services.CUPSEntry
		wantReason string
		wantHours  int
	}{
		{"cantidad", services.CUPSEntry{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 12}, "video_cantidad", 12},
		{"código", services.CUPSEntry{Code: "891901-6", Name: "VIDEOTELEMETRIA", Quantity: 1}, "video_codigo", 6},
		{"nombre", services.CUPSEntry{Code: "891901", Name: "VIDEOTELEMETRIA 12 HORAS", Quantity: 1}, "video_nombre", 12},
		{"observaciones", services.CUPSEntry{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 1, Observations: "12 HORAS"}, "video_observaciones", 0},
		{"sin horas", services.CUPSEntry{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 1}, "video_ninguna", 0},
		{"asesor", services.CUPSEntry{Code: "891901", Quantity: 12}, "", 0},
		{"EEG", services.CUPSEntry{Code: "891402", Name: "ELECTROENCEFALOGRAMA 12 HORAS", Quantity: 1}, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, _ := specialCatalog()
			sess := testSess(sm.StateValidateOCR)
			raw, _ := json.Marshal([]services.CUPSEntry{c.cup})
			sess.Context["ocr_cups_json"] = string(raw)
			var got []domain.FlowEvent
			for _, e := range captureFlowEvents(t, func() {
				if _, err := validateOCRHandler(repo, nil, nil)(context.Background(), sess, textM("")); err != nil {
					t.Fatal(err)
				}
			}) {
				if e.Step == "video_hours_read" {
					got = append(got, e)
				}
			}
			if c.wantReason == "" {
				if len(got) != 0 {
					t.Fatalf("no debía medirse: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Flow != "agendar" || got[0].Reason != c.wantReason || got[0].Attrs["hours"] != c.wantHours {
				t.Fatalf("evento: got %+v, quería %s con %d horas", got, c.wantReason, c.wantHours)
			}
		})
	}
}

// videoCatalog: una resonancia y el video con su fila base (casilla marcada).
var videoCatalog = []domain.Procedure{
	{ID: 3, Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO", IsActive: true},
	{ID: 20, Code: "891901", Name: "MONITORIZACION ELECTROENCEFALOGRAFICA POR VIDEO Y RADIO", IsActive: true, BotSchedules: true},
}

func validatedCups(t *testing.T, res *sm.StateResult) []services.CUPSEntry {
	t.Helper()
	var cups []services.CUPSEntry
	if err := json.Unmarshal([]byte(res.UpdateCtx["ocr_cups_json"]), &cups); err != nil {
		t.Fatalf("ocr_cups_json: %v (%s %v)", err, res.NextState, res.UpdateCtx)
	}
	return cups
}

// Un video con duración clara sale de VALIDATE_OCR como 891901-N, cantidad 1, aunque esa fila no exista:
// la base manda. También si la orden no traía código y se asignó por nombre.
func TestValidateOCR_VideoKeepsHours(t *testing.T) {
	ownRow := append(slices.Clone(videoCatalog), domain.Procedure{ID: 21, Code: "891901-12", Name: "OTRA FILA", IsActive: true, RequiredSpaces: 12})
	for name, c := range map[string]struct {
		catalog []domain.Procedure
		cup     services.CUPSEntry
	}{
		"cantidad":         {videoCatalog, services.CUPSEntry{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 12}},
		"sufijo":           {videoCatalog, services.CUPSEntry{Code: "891901-12", Name: "VIDEOTELEMETRIA", Quantity: 1}},
		"con fila propia":  {ownRow, services.CUPSEntry{Code: "891901-12", Name: "VIDEOTELEMETRIA", Quantity: 1}},
		"sin código":       {videoCatalog, services.CUPSEntry{Name: "MONITORIZACION ELECTROENCEFALOGRAFICA POR VIDEO Y RADIO", Quantity: 12}},
		"/bot cups (12 h)": {videoCatalog, services.CUPSEntry{Code: "891901", Quantity: 12}},
	} {
		t.Run(name, func(t *testing.T) {
			res, _, _ := runValidateWith(t, c.catalog, []services.CUPSEntry{c.cup}, "", nil)
			cups := validatedCups(t, res)
			if res.NextState != sm.StateConfirmOCRResult || len(cups) != 1 || cups[0].Code != "891901-12" || cups[0].Quantity != 1 ||
				!strings.HasPrefix(cups[0].Name, "MONITORIZACION") {
				t.Fatalf("%s %+v", res.NextState, cups)
			}
		})
	}
}

func TestValidateOCR_TwoVideoDurations(t *testing.T) {
	for name, second := range map[string]services.CUPSEntry{
		"otra duración": {Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 6},
		"sin duración":  {Code: "891901-1", Name: "VIDEOTELEMETRIA", Quantity: 1},
	} {
		t.Run(name, func(t *testing.T) {
			res, _, _ := runValidateWith(t, videoCatalog, []services.CUPSEntry{{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 12}, second}, "", nil)
			if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSpecialStudiesMultiple {
				t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
			}
		})
	}
}

// Con la casilla apagada nada cambia: el mismo video en dos líneas, una sin horas, cuenta como uno, y la
// resonancia de la misma orden la sigue agendando el bot.
func TestValidateOCR_RepeatedVideoWithCheckboxOff(t *testing.T) {
	off := slices.Clone(videoCatalog)
	off[1].BotSchedules = false
	res, _, _ := runValidateWith(t, off, []services.CUPSEntry{
		{Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO", Quantity: 1},
		{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 12},
		{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 1},
	}, "", nil)
	if res.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
	}
}

// Review Focus 1: la segunda foto de la misma orden trae el mismo video escrito de otra forma.
func TestValidateOCR_SecondPhotoSameVideo(t *testing.T) {
	merged, _ := mergeCupsJSON(`[{"cups_code":"891901-12","cups_name":"MONITORIZACION ELECTROENCEFALOGRAFICA POR VIDEO Y RADIO","quantity":1}]`,
		[]services.CUPSEntry{{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 12}})
	var cups []services.CUPSEntry
	if err := json.Unmarshal([]byte(merged), &cups); err != nil || len(cups) != 2 {
		t.Fatalf("fusión: %v %s", err, merged)
	}
	res, _, _ := runValidateWith(t, videoCatalog, cups, "", nil)
	if got := validatedCups(t, res); res.NextState != sm.StateConfirmOCRResult || len(got) != 1 || got[0].Code != "891901-12" {
		t.Fatalf("got %s %+v", res.NextState, got)
	}
}

// La casilla decide: un video de 12 h sigue como cualquier CUPS con ella marcada, y va al asesor sin ella.
func TestVideoWithHours_CheckboxDecides(t *testing.T) {
	for name, c := range map[string]struct {
		marked []string
		want   string
	}{
		"marcada":    {[]string{"891901"}, sm.StateAskContrasted},
		"desmarcada": {nil, sm.StateEscalateToAgent},
	} {
		t.Run(name, func(t *testing.T) {
			repo, _ := specialCatalog(c.marked...)
			sess := testSess(sm.StateValidateOCR)
			raw, _ := json.Marshal([]services.CUPSEntry{{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 12}})
			sess.Context["ocr_cups_json"] = string(raw)
			res, err := validateOCRHandler(repo, nil, nil)(context.Background(), sess, textM(""))
			if err != nil {
				t.Fatal(err)
			}
			res, err = checkSpecialCupsHandler(repo)(context.Background(),
				specialSess(sm.StateCheckSpecialCups, validatedCups(t, res)[0].Code), textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != c.want {
				t.Fatalf("got %s, want %s", res.NextState, c.want)
			}
			if c.want == sm.StateEscalateToAgent && res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSleepStudy {
				t.Fatalf("motivo: %v", res.UpdateCtx)
			}
		})
	}
}

// La casilla que se apaga con el paciente eligiendo horario corta antes de grabar.
func TestCreateAppointment_VideoCheckboxTurnedOff_Escalates(t *testing.T) {
	apptRepo := &testutil.MockAppointmentRepo{
		CreateFn: func(context.Context, domain.CreateAppointmentInput) (*domain.Appointment, error) {
			t.Error("no se graba")
			return &domain.Appointment{ID: "100"}, nil
		},
	}
	repo, _ := specialCatalog()
	h := createAppointmentHandler(services.NewAppointmentService(apptRepo, nil), nil, nil, repo, &testutil.MockWaitingListCreator{}, nil)
	slots := sampleSlots()
	sess := specialSess(sm.StateCreateAppointment, "891901-12")
	sess.Context["available_slots_json"] = slotsJSON(slots)
	sess.Context["selected_slot_id"] = slotKey(&slots[0])
	sess.Context["patient_id"] = "PAT001"
	res, err := h(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSleepStudy {
		t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
	}
}

func TestCheckSpecialCups_VideoWithSedation_Escalates(t *testing.T) {
	repo, _ := specialCatalog("891901")
	sess := specialSess(sm.StateCheckSpecialCups, "891901-12")
	sess.Context["ocr_is_sedated"] = "1"
	res, err := checkSpecialCupsHandler(repo)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("got %s", res.NextState)
	}
}

// El paciente ve las horas en «¿Es correcto?», y revalidar la orden (otra foto) no las repite.
func TestVideoNameShowsHours(t *testing.T) {
	const want = "MONITORIZACION ELECTROENCEFALOGRAFICA POR VIDEO Y RADIO (12 horas)"
	cups := []services.CUPSEntry{{Code: "891901", Name: "VIDEOTELEMETRIA", Quantity: 12}}
	for range 2 {
		res, _, _ := runValidateWith(t, videoCatalog, cups, "", nil)
		cups = validatedCups(t, res)
		if len(cups) != 1 || cups[0].Name != want || cups[0].Code != "891901-12" {
			t.Fatalf("got %+v", cups)
		}
		if body := res.Messages[len(res.Messages)-1].(*sm.ButtonMessage).Text; !strings.Contains(body, "*"+want+"*") || strings.Contains(body, "Cantidad") {
			t.Fatalf("lo que ve el paciente: %q", body)
		}
	}
}

// La búsqueda manual no ofrece las filas con duración: el paciente no la elige.
func TestManualSearch_HidesVideoDurations(t *testing.T) {
	search := func(found ...domain.Procedure) *sm.StateResult {
		repo := &testutil.MockProcedureRepo{SearchByNameFn: func(context.Context, string) ([]domain.Procedure, error) { return found, nil }}
		res, err := askManualCupsHandler(repo)(context.Background(), testSess(sm.StateAskManualCups), textM("video"))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	twelve := domain.Procedure{ID: 21, Code: "891901-12", Name: "VIDEO 12 HORAS", IsActive: true}
	if res := search(twelve); res.NextState != sm.StateAskManualCups || !strings.Contains(firstText(t, res), "No encontramos") {
		t.Fatalf("solo filas con duración: %s %q", res.NextState, firstText(t, res))
	}
	res := search(twelve, domain.Procedure{ID: 20, Code: "891901", Name: "VIDEO", IsActive: true})
	if res.NextState != sm.StateCheckSpecialCups || res.UpdateCtx["cups_code"] != "891901" {
		t.Fatalf("queda solo el código a secas: %s %v", res.NextState, res.UpdateCtx)
	}
}

// El campo de CUPS del asesor rechaza el video que el bot no podría agendar (solo con la casilla marcada).
func TestAgentCupsReturnInput_VideoHours(t *testing.T) {
	marked, _ := specialCatalog("891901")
	unmarked, _ := specialCatalog()
	if rej := agentCupsReturnInput(marked).Validate(nil, "891901"); !strings.Contains(rej.Reason, "891901-12") {
		t.Errorf("sin horas: %q", rej.Reason)
	}
	if rej := agentCupsReturnInput(marked).Validate(nil, "891901:12"); rej.Reason != "" {
		t.Errorf("con horas: %q", rej.Reason)
	}
	if rej := agentCupsReturnInput(unmarked).Validate(nil, "891901"); rej.Reason != "" {
		t.Errorf("casilla apagada: %q", rej.Reason)
	}
}

// Al reprogramar, la búsqueda descuenta la cita que se mueve: un día lleno por ella sigue ofreciéndose.
func TestSearchSlots_VideoRescheduleExcludesItself(t *testing.T) {
	day := time.Now().AddDate(0, 0, 2)
	repo := &testutil.MockProcedureRepo{
		FindByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
			if code != "891901" {
				return nil, nil
			}
			return &domain.Procedure{
				Code: code, IsActive: true, BotSchedules: true, Address: "Calle 1 # 2-3", Preparation: "Venir con el cabello limpio",
			}, nil
		},
	}
	repo.FindSubjectTypeForCupsFn = func(context.Context, string) (int, error) { return 14, nil }
	repo.FindMedicosForCupsFn = func(context.Context, string) ([]int, error) { return []int{24}, nil }
	svc := services.NewSlotService(repo, &testutil.MockScheduleRepo{
		FindAvailableSlotsFn: func(context.Context, int, string, []int) ([]domain.AvailableSlotRow, error) {
			at := time.Date(day.Year(), day.Month(), day.Day(), 5, 35, 0, 0, time.UTC)
			return []domain.AvailableSlotRow{{SlotTime: at, DoctorDocument: "1000000024", DoctorSiesaCode: "24", AgendaID: 7, DurationMin: 5}}, nil
		},
	})
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2020-01-01": true})
	})
	svc.SetVideoBookingSource(sixVideos(day))
	for id, want := range map[string]string{"APT-0": sm.StateShowSlots, "APT-OTRA": sm.StateNoSlotsAvailable} {
		sess := specialSess(sm.StateSearchSlots, "891901-12")
		sess.Context["reschedule_appt_id"] = id
		res, err := searchSlotsHandler(svc, nil, repo, nil, nil)(context.Background(), sess, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != want {
			t.Errorf("%s: got %s, want %s", id, res.NextState, want)
		}
		if want != sm.StateShowSlots {
			continue
		}
		// La dirección y la preparación son las de la fila base.
		if !strings.Contains(res.UpdateCtx["available_slots_json"], "Calle 1 # 2-3") || res.UpdateCtx["cups_preparation"] != "Venir con el cabello limpio" {
			t.Errorf("fila base: %v", res.UpdateCtx)
		}
	}
}

// sixVideos son seis videos de 12 horas ese día, con ids APT-0 a APT-5.
type sixVideos time.Time

func (d sixVideos) FindVideoBookings(context.Context, time.Time, time.Time) ([]domain.VideoBooking, error) {
	var out []domain.VideoBooking
	for i := range 6 {
		out = append(out, domain.VideoBooking{AppointmentID: fmt.Sprintf("APT-%d", i), Date: time.Time(d), Hours: 12})
	}
	return out, nil
}
