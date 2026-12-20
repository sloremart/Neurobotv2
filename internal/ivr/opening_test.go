package ivr

import (
	"strings"
	"testing"
	"time"
)

// Lo primero que se oye presenta la llamada y a Neuro, y luego avisa de la grabación (decisión del
// dueño, 2026-12-16): quien no sabe quién llama cuelga en el aviso.
func TestOpening_IntroducesCenterBeforeRecordingNotice(t *testing.T) {
	got := noticeText(testParams)
	want := "Esta llamada es importante. Te hablamos de Neurodx. Esta llamada será grabada."
	if got != want {
		t.Fatalf("aviso = %q, quiero %q", got, want)
	}
	g := greeting(testParams)
	if !strings.HasPrefix(g, "Hola Ana, te recordamos tu cita el día jueves 3 de diciembre a las 8:00") || strings.Contains(g, "te hablamos") {
		t.Fatalf("recordatorio = %q", g)
	}
}

// Al contestar se espera un momento en silencio antes de hablar (la persona dice «¿aló?»).
func TestOpening_PausesBeforeSpeaking(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{
		DetectVoicemail: true, DetectWait: time.Minute, BeepWait: time.Minute,
		AnswerPause: 80 * time.Millisecond,
	})
	id, err := e.PlaceCall("+573001112233", testParams)
	if err != nil {
		t.Fatal(err)
	}
	e.process(ev("call.answered", id))
	if api.count("speak") != 0 {
		t.Fatal("habló sin la pausa")
	}
	waitCount(t, api, "speak", 1)
	if s, _ := api.last("speak"); s.payload != noticeText(testParams) {
		t.Fatalf("primer texto = %q", s.payload)
	}
}

// Un buzón detectado durante la pausa no oye el aviso: se espera el tono.
func TestOpening_MachineDuringPauseSkipsNotice(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{
		DetectVoicemail: true, DetectWait: time.Minute, BeepWait: time.Minute,
		AnswerPause: 50 * time.Millisecond,
	})
	id, _ := e.PlaceCall("+573001112233", testParams)
	e.process(ev("call.answered", id))
	e.process(ev(evDetection, id, result("machine")))
	time.Sleep(120 * time.Millisecond)
	if api.count("speak") != 0 || api.count("gather") != 0 {
		t.Fatalf("habló en el buzón antes del tono: %+v", api.all())
	}
	e.process(ev(evGreetingEnded, id, result("beep_detected")))
	if api.count("speak") != 1 {
		t.Fatal("no dejó el mensaje")
	}
}

// El aviso es más largo que la espera del veredicto: el recordatorio no lo pisa, empieza al terminar.
func TestOpening_ReminderWaitsForNoticeEnd(t *testing.T) {
	e, api, _, id := detectRig(t, Config{DetectWait: 10 * time.Millisecond})
	time.Sleep(60 * time.Millisecond)
	if api.count("gather") != 0 {
		t.Fatal("el recordatorio empezó con el aviso sonando")
	}
	noticeEnds(e, id)
	waitCount(t, api, "gather", 1)
}

// verdictRig contesta una llamada con detección y la espera del veredicto antes del aviso (Telnyx,
// 2026-12-20: el aviso dicho mientras detecta ensucia el veredicto).
func verdictRig(t *testing.T, verdictWait time.Duration) (*Engine, *fakeAPI, string) {
	t.Helper()
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{
		DetectVoicemail: true, DetectWait: time.Minute, BeepWait: time.Minute,
		AnswerPause: 20 * time.Millisecond, VerdictWait: verdictWait,
	})
	id, err := e.PlaceCall("+573001112233", testParams)
	if err != nil {
		t.Fatal(err)
	}
	e.process(ev("call.answered", id))
	return e, api, id
}

// Pasada la pausa, sin veredicto, no se habla: el detector escucha solo al otro lado.
func TestOpening_SilentUntilVerdict(t *testing.T) {
	e, api, id := verdictRig(t, time.Minute)
	time.Sleep(80 * time.Millisecond)
	if api.count("speak") != 0 {
		t.Fatalf("habló mientras el detector escuchaba: %+v", api.all())
	}
	e.process(ev(evDetection, id, result("human_residence")))
	if s, ok := api.last("speak"); !ok || s.payload != noticeText(testParams) {
		t.Fatalf("tras el veredicto de persona debe sonar el aviso: %+v", api.all())
	}
	noticeEnds(e, id)
	if api.count("gather") != 1 {
		t.Fatalf("persona ya sabida: el recordatorio sigue al aviso: %+v", api.all())
	}
}

// El veredicto llega antes de que acabe la pausa: se habla al terminar la pausa, no antes.
func TestOpening_VerdictDuringPauseKeepsThePause(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{
		DetectVoicemail: true, DetectWait: time.Minute, BeepWait: time.Minute,
		AnswerPause: 80 * time.Millisecond, VerdictWait: time.Minute,
	})
	id, _ := e.PlaceCall("+573001112233", testParams)
	e.process(ev("call.answered", id))
	e.process(ev(evDetection, id, result("human_residence")))
	if api.count("speak") != 0 {
		t.Fatal("habló sin la pausa")
	}
	waitCount(t, api, "speak", 1)
}

// Sin veredicto en VerdictWait se habla igual (como a una persona), sin pasar del tope.
func TestOpening_NoVerdictSpeaksAfterVerdictWait(t *testing.T) {
	e, api, id := verdictRig(t, 60*time.Millisecond)
	waitCount(t, api, "speak", 1)
	if s, _ := api.last("speak"); s.payload != noticeText(testParams) {
		t.Fatalf("primer texto = %q", s.payload)
	}
	e.process(ev(evDetection, id, result("human_residence"))) // tardío: ya no repite el aviso
	if api.count("speak") != 1 {
		t.Fatalf("repitió el aviso: %+v", api.all())
	}
}

// Buzón en la espera: no se dice el aviso; se espera el tono como siempre.
func TestOpening_MachineDuringVerdictWaitSkipsNotice(t *testing.T) {
	e, api, id := verdictRig(t, 60*time.Millisecond)
	time.Sleep(30 * time.Millisecond)
	e.process(ev(evDetection, id, result("machine")))
	time.Sleep(100 * time.Millisecond)
	if api.count("speak") != 0 || api.count("gather") != 0 {
		t.Fatalf("habló en el buzón antes del tono: %+v", api.all())
	}
}

// Colgada en la espera: el plazo no manda comandos a una llamada muerta.
func TestOpening_HangupDuringVerdictWait(t *testing.T) {
	e, api, id := verdictRig(t, 40*time.Millisecond)
	e.process(ev("call.hangup", id))
	time.Sleep(100 * time.Millisecond)
	if api.count("speak") != 0 {
		t.Fatalf("habló en una llamada colgada: %+v", api.all())
	}
}

// Telnyx no ordena los avisos: un buzón sabido antes de «contestada» no oye el aviso ni espera; se
// espera el tono.
func TestOpening_MachineBeforeAnsweredWaitsBeep(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{
		DetectVoicemail: true, DetectWait: time.Minute, BeepWait: time.Minute,
		AnswerPause: 20 * time.Millisecond, VerdictWait: 40 * time.Millisecond,
	})
	id, _ := e.PlaceCall("+573001112233", testParams)
	e.process(ev(evDetection, id, result("machine")))
	e.process(ev("call.answered", id))
	time.Sleep(100 * time.Millisecond)
	if api.count("speak") != 0 || api.count("gather") != 0 {
		t.Fatalf("habló en el buzón antes del tono: %+v", api.all())
	}
	e.process(ev(evGreetingEnded, id, result("beep_detected")))
	if s, ok := api.last("speak"); !ok || s.payload != voicemailText(testParams) {
		t.Fatalf("no dejó el mensaje del buzón: %+v", api.all())
	}
}
