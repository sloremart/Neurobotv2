package notifications

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/testutil/fakenectar"
)

const passKey = "nectar:77"

// passManager tiene un aviso ENTREGADO en espera bajo la conversación 77.
func passManager(t *testing.T, notifType string) *NotificationManager {
	t.Helper()
	client := bird.NewClient(&config.Config{})
	client.SetNectar(&fakenectar.Bridge{})
	mgr := NewNotificationManager(client, nil, &config.Config{})
	registerPass(t, mgr, notifType)
	t.Cleanup(func() {
		if p, ok := mgr.LoadPendingForTest(passKey); ok && p.Timer != nil {
			p.Timer.Stop()
		}
	})
	return mgr
}

func registerPass(t *testing.T, mgr *NotificationManager, notifType string) {
	t.Helper()
	if !mgr.RegisterPending(PendingNotification{Type: notifType, Phone: passKey, AppointmentID: "A1"}) {
		t.Fatal("register")
	}
}

// Marcado, el aviso no consume ningún mensaje ni cambia: sigue vivo para su botón y para el IVR.
func TestLetMessagesThrough_PendingStaysIntact(t *testing.T) {
	mgr := passManager(t, "confirmation")
	before, _ := mgr.LoadPendingForTest(passKey)
	timer, expires := before.Timer, before.ExpiresAt

	mgr.LetMessagesThrough(passKey)
	for i := range 6 {
		if mgr.HandleInvalidInput(passKey, "77") {
			t.Fatalf("mensaje %d consumido", i+1)
		}
	}
	p, ok := mgr.LoadPendingForTest(passKey)
	if !ok || p.InvalidInputs != 0 || p.RetryCount != 0 || p.Unsent || p.Timer != timer || !p.ExpiresAt.Equal(expires) {
		t.Fatalf("el pending debe quedar igual: ok=%v %+v", ok, p)
	}
}

func TestLetMessagesThrough_UnmarkedAndNewReminder(t *testing.T) {
	mgr := passManager(t, "confirmation")
	mgr.LetMessagesThrough("nectar:otra") // sin pending: nada
	if !mgr.HandleInvalidInput(passKey, "77") || mgr.PassesPostback(passKey, "ct_2") {
		t.Fatal("sin marca, el aviso sigue consumiendo como siempre")
	}
	mgr.LetMessagesThrough(passKey)
	registerPass(t, mgr, "confirmation") // recordatorio nuevo
	if !mgr.HandleInvalidInput(passKey, "77") {
		t.Fatal("un recordatorio nuevo empieza sin la marca")
	}
}

// Con la marca solo resuelven los botones del propio aviso. Néctar manda el título de los de la plantilla y
// el id de los que reenvía HandleInvalidInput.
func TestPassesPostback_OwnButtonsStillResolve(t *testing.T) {
	own := map[string][]string{
		"confirmation": {"Confirmar", "CONFIRMAR", "Reprogramar", "Cancelar", "reprogramar", "cancelar"},
		"cancellation": {"Entendido", "Reprogramar", "understood"},
		"waiting_list": {"Agendar", "No, gracias", "wl_schedule", "wl_decline"},
	}
	for typ, ids := range own {
		mgr := passManager(t, typ)
		mgr.LetMessagesThrough(passKey)
		for _, id := range ids {
			if mgr.PassesPostback(passKey, id) {
				t.Errorf("%s: %q es su botón y debe resolverlo", typ, id)
			}
		}
	}
	mgr := passManager(t, "confirmation")
	mgr.LetMessagesThrough(passKey)
	if !mgr.PassesPostback(passKey, "Entendido") {
		t.Error("el botón de otra plantilla no responde a este aviso")
	}
}

// Ningún botón ni fila del flujo de chat puede resolver un aviso marcado: «confirm» de NOTIF_PENDING o
// «agendar» del menú confirmarían (o agendarían) una cita que el paciente no estaba mirando. Se leen los ids
// del código para que uno nuevo que choque haga fallar esta prueba.
func TestPassesPostback_FlowButtonsNeverResolve(t *testing.T) {
	files, err := filepath.Glob("../statemachine/handlers/*.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?:Payload|ID):\s*"([^"]+)"|payloadOption\("[^"]*", "([^"]+)"`)
	ids := map[string]bool{"voz_seguir": true, "ct_2": true, "slot_1": true, "result_1": true}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			ids[m[1]+m[2]] = true
		}
	}
	for _, must := range []string{"confirm", "cancel", "reschedule", "agendar", "booking_confirm", "booking_change", "wl_no"} {
		if !ids[must] {
			t.Fatalf("la lectura de ids no encontró %q (%d ids)", must, len(ids))
		}
	}
	for _, typ := range []string{"confirmation", "reschedule", "cancellation", "waiting_list"} {
		mgr := passManager(t, typ)
		mgr.LetMessagesThrough(passKey)
		for id := range ids {
			if !mgr.PassesPostback(passKey, id) {
				t.Errorf("%s: el botón %q del flujo resolvería el aviso", typ, id)
			}
		}
	}
}
