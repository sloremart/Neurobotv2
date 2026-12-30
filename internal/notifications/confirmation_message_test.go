package notifications

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
)

// prepFinder devuelve la ficha de cada CUPS que tenga.
type prepFinder map[string]*domain.Procedure

func (p prepFinder) FindByCode(_ context.Context, code string) (*domain.Procedure, error) {
	return p[code], nil
}

// El mensaje de «cita confirmada» queda fijado texto a texto: es el mismo de antes de compartirlo
// con el proceso de fondo de D-04 (fecha y hora de la cita recordada, procedimientos de todas las
// citas del día sin repetir, la primera dirección y las preparaciones con su video).
func TestBuildConfirmationMessage_Golden(t *testing.T) {
	m := &NotificationManager{procRepo: prepFinder{
		"890271": {Address: "Calle 1 # 2-3", MapsURL: "https://maps/1", Preparation: "Ayuno de 8 horas", VideoURL: "https://v/1"},
		"891509": {Address: "Otra sede", Preparation: "Traer exámenes"},
	}}
	appt := domain.Appointment{
		ID: "A1", Date: time.Date(2026, 11, 5, 0, 0, 0, 0, time.Local), TimeSlot: "202611051030",
		Procedures: []domain.AppointmentProcedure{{CupCode: "890271", CupName: "EMG"}},
	}
	other := domain.Appointment{
		ID: "A2", Procedures: []domain.AppointmentProcedure{{CupCode: "891509", CupName: "NC"}, {CupCode: "890271", CupName: "EMG"}},
	}

	got := m.buildConfirmationMessage(context.Background(), &appt, []domain.Appointment{appt, other})

	want := "Tu cita ha sido confirmada!\n\n" +
		"*Fecha:* Jueves 5 de Noviembre de 2026\n" +
		"*Hora:* 10:30 AM\n" +
		"*Procedimiento:* EMG y NC\n" +
		"*Dirección:* Calle 1 # 2-3\n\n" +
		"*Preparación:*\n" +
		"- Para *EMG*: Ayuno de 8 horas\n" +
		"  📹 Video: https://v/1\n" +
		"- Para *NC*: Traer exámenes\n\n" +
		"Recuerda presentarte 30 minutos antes para realizar el proceso de facturación. Te esperamos!"
	if got != want {
		t.Fatalf("mensaje =\n%q\nwant\n%q", got, want)
	}
}

// mriPrep es una preparación del largo de las de resonancia del catálogo (unos 1.500 caracteres).
func mriPrep(first string) string {
	return first + strings.Repeat(" Asistir con ropa cómoda y sin objetos de valor.", 30)
}

// Con tres resonancias o más, el mensaje pasaba de 4.096 caracteres y WhatsApp lo rechazaba: el paciente
// confirmaba y no recibía nada.
func TestBuildConfirmationMessage_SamePreparationOnce(t *testing.T) {
	m := &NotificationManager{procRepo: prepFinder{
		"883101": {Preparation: mriPrep("Ayuno.")}, "883210": {Preparation: mriPrep("Ayuno.") + " "}, "883230": {Preparation: mriPrep("Ayuno.")},
	}}
	appt := domain.Appointment{ID: "A1", TimeSlot: "202611051030", Procedures: []domain.AppointmentProcedure{
		{CupCode: "883101", CupName: "RM CEREBRO"}, {CupCode: "883210", CupName: "RM CERVICAL"}, {CupCode: "883230", CupName: "RM LUMBAR"},
	}}
	got := m.buildConfirmationMessage(context.Background(), &appt, []domain.Appointment{appt})
	if strings.Count(got, "Ayuno.") != 1 || !strings.Contains(got, "- Para *RM CEREBRO*, *RM CERVICAL* y *RM LUMBAR*: Ayuno.") {
		t.Fatalf("la preparación no salió una sola vez con sus tres estudios (%d caracteres)", len([]rune(got)))
	}
}

// Si las preparaciones son distintas y no caben juntas, la confirmación sale en varios mensajes.
func TestHandleConfirmation_LongMessageGoesInParts(t *testing.T) {
	var mu sync.Mutex
	var texts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Body struct {
				Text struct {
					Text string `json:"text"`
				} `json:"text"`
			} `json:"body"`
		}
		if json.Unmarshal(raw, &in) == nil && in.Body.Text.Text != "" {
			mu.Lock()
			texts = append(texts, in.Body.Text.Text)
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"id":"m1"}`))
	}))
	defer srv.Close()

	repo := &mockApptRepoNotif{
		findByIDFn: func(_ context.Context, id string) (*domain.Appointment, error) {
			a := sampleAppt()
			a.ID = id
			a.Procedures = []domain.AppointmentProcedure{{CupCode: "1", CupName: "A"}, {CupCode: "2", CupName: "B"}, {CupCode: "3", CupName: "C"}}
			return &a, nil
		},
		confirmFn: func(context.Context, string, string, string) error { return nil },
	}
	mgr := NewNotificationManager(bird.NewClientForTest(srv.URL), services.NewAppointmentService(repo, nil), &config.Config{})
	mgr.SetProcedureRepo(prepFinder{"1": {Preparation: mriPrep("Uno.")}, "2": {Preparation: mriPrep("Dos.")}, "3": {Preparation: mriPrep("Tres.")}})
	mgr.RegisterPending(PendingNotification{Type: "confirmation", Phone: "+573001234567", AppointmentID: "APT001"})
	mgr.HandleResponse("+573001234567", "confirm", "conv-1")

	mu.Lock()
	defer mu.Unlock()
	if len(texts) != 2 || !strings.Contains(texts[0], "Uno.") || !strings.Contains(texts[1], "Tres.") || !strings.HasSuffix(texts[1], "Te esperamos!") {
		t.Fatalf("mensajes = %d", len(texts))
	}
	for i, s := range texts {
		if n := len([]rune(s)); n > 4096 {
			t.Fatalf("parte %d de %d caracteres", i, n)
		}
	}
}

// La confirmación que se aplica cuando SIESA vuelve también sale en varios mensajes si no cabe en uno.
func TestSiesaPending_LongConfirmationGoesInParts(t *testing.T) {
	h := newSiesaHarness(t)
	h.mgr.SetProcedureRepo(prepFinder{"1": {Preparation: mriPrep("Uno.")}, "2": {Preparation: mriPrep("Dos.")}, "3": {Preparation: mriPrep("Tres.")}})
	h.siesa.set(func(f *siesaFake) {
		f.readDown = true
		f.appt.Procedures = []domain.AppointmentProcedure{{CupCode: "1", CupName: "A"}, {CupCode: "2", CupName: "B"}, {CupCode: "3", CupName: "C"}}
	})
	h.respond("confirm")
	h.siesa.set(func(f *siesaFake) { f.readDown = false })
	h.pass(time.Now())
	if h.bird.count(confirmedDetailsPrefix) != 1 || h.bird.count("- Para *C*: Tres.") != 1 {
		t.Fatalf("la confirmación no salió en dos partes")
	}
	h.bird.mu.Lock()
	defer h.bird.mu.Unlock()
	for _, body := range h.bird.bodies {
		if strings.Contains(body, confirmedDetailsPrefix) && strings.Contains(body, "- Para *C*: Tres.") {
			t.Fatal("la confirmación salió en un solo mensaje")
		}
	}
}
