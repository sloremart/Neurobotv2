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
	want := "Esta llamada es importante. Te hablamos de Neurodx. Esta llamada puede ser grabada."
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
