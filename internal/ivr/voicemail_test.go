package ivr

import (
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

func result(r string) func(*telnyx.Event) { return func(e *telnyx.Event) { e.Result = r } }

func clientState(s string) func(*telnyx.Event) { return func(e *telnyx.Event) { e.ClientState = s } }

// detectRig deja una llamada contestada, con el aviso de grabación sonando.
func detectRig(t *testing.T, cfg Config) (*Engine, *fakeAPI, *fakeApplier, string) {
	t.Helper()
	cfg.DetectVoicemail = true
	if cfg.DetectWait == 0 {
		cfg.DetectWait = time.Minute
	}
	if cfg.BeepWait == 0 {
		cfg.BeepWait = time.Minute
	}
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, cfg)
	id, err := e.PlaceCall("+573001112233", testParams)
	if err != nil {
		t.Fatal(err)
	}
	if !api.lastDial.DetectMachine {
		t.Fatal("el dial no pide la detección")
	}
	e.process(ev("call.answered", id))
	if got := api.all(); len(got) != 2 || got[1].kind != "speak" || got[1].payload != noticeText(testParams) {
		t.Fatalf("al contestar solo debe oírse el aviso de grabación: %+v", got)
	}
	return e, api, app, id
}

func noticeEnds(e *Engine, id string) {
	e.process(ev("call.speak.ended", id, clientState(noticeClientState)))
}

func waitCount(t *testing.T, api *fakeAPI, kind string, n int) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); api.count(kind) < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s: %d, quiero %d", kind, api.count(kind), n)
		}
	}
}

// Una persona oye el aviso y, terminado este y sabido que es persona, el recordatorio: en cualquier orden.
func TestVoicemail_HumanGetsReminder(t *testing.T) {
	for _, verdict := range []string{"human_residence", "human_business", "not_sure", "silence"} {
		for _, noticeFirst := range []bool{true, false} {
			e, api, app, id := detectRig(t, Config{})
			detected := func() { e.process(ev(evDetection, id, result(verdict))) }
			if noticeFirst {
				noticeEnds(e, id)
			} else {
				detected()
			}
			if api.count("gather") != 0 {
				t.Fatal("el recordatorio salió antes de tiempo")
			}
			if noticeFirst {
				detected()
			} else {
				noticeEnds(e, id)
			}
			g, ok := api.last("gather")
			if !ok || !strings.Contains(g.payload, "Ana") || strings.Contains(g.payload, noticeText(testParams)) {
				t.Fatalf("%s: recordatorio = %+v", verdict, g)
			}
			e.process(ev("call.gather.ended", id, digits("1")))
			waitCount(t, api, "speak", 2)
			if k := app.keys(); len(k) != 1 || k[0] != "1" {
				t.Fatalf("teclas = %v", k)
			}
		}
	}
}

// Sin veredicto a tiempo se le habla como a una persona.
func TestVoicemail_NoVerdictInTime(t *testing.T) {
	e, api, _, id := detectRig(t, Config{DetectWait: 20 * time.Millisecond})
	noticeEnds(e, id)
	waitCount(t, api, "gather", 1)
}

// En el buzón: nada hasta el tono; luego un mensaje corto sin nombre, hora ni dirección, y cuelga.
// La cita queda como «no contestada».
func TestVoicemail_MachineLeavesShortMessageAfterBeep(t *testing.T) {
	e, api, app, id := detectRig(t, Config{})
	noticeEnds(e, id)
	e.process(ev(evDetection, id, result("machine")))
	if api.count("speak") != 1 || api.count("gather") != 0 {
		t.Fatalf("habló antes del tono: %+v", api.all())
	}
	e.process(ev(evGreetingEnded, id, result("beep_detected")))
	e.process(ev(evGreetingEnded, id, result("no_beep_detected"))) // repetido: no habla dos veces
	s, _ := api.last("speak")
	if api.count("speak") != 2 || api.count("gather") != 0 {
		t.Fatalf("comandos: %+v", api.all())
	}
	if !strings.Contains(s.payload, "Neurodx") || !strings.Contains(s.payload, "jueves 3 de diciembre") {
		t.Fatalf("mensaje = %q", s.payload)
	}
	for _, private := range []string{"Ana", "8:00", "Calle 1", "oprime"} {
		if strings.Contains(s.payload, private) {
			t.Fatalf("el buzón recibe %q: %q", private, s.payload)
		}
	}
	e.process(ev("call.speak.ended", id, clientState(s.clientState)))
	if api.count("hangup") != 1 {
		t.Fatal("no colgó tras el mensaje")
	}
	e.process(ev("call.hangup", id))
	time.Sleep(60 * time.Millisecond)
	app.mu.Lock()
	defer app.mu.Unlock()
	if len(app.applied) != 0 || len(app.completed) != 1 {
		t.Fatalf("aplicadas %v, cerradas %v", app.applied, app.completed)
	}
}

// El tono puede llegar sin veredicto previo, y puede no llegar nunca.
func TestVoicemail_BeepWithoutVerdictAndNoBeep(t *testing.T) {
	e, api, _, id := detectRig(t, Config{})
	e.process(ev(evGreetingEnded, id, result("beep_detected")))
	if api.count("speak") != 2 {
		t.Fatal("el tono solo no dejó mensaje")
	}
	e2, api2, _, id2 := detectRig(t, Config{BeepWait: 20 * time.Millisecond})
	e2.process(ev(evDetection, id2, result("machine")))
	waitCount(t, api2, "speak", 2)
}

// El veredicto tardío de buzón corta el recordatorio; el tono de una tecla no se toma por buzón.
func TestVoicemail_LateVerdict(t *testing.T) {
	e, api, _, id := detectRig(t, Config{DetectWait: 10 * time.Millisecond})
	noticeEnds(e, id)
	waitCount(t, api, "gather", 1)
	e.process(ev(evGreetingEnded, id, result("beep_detected")))
	if api.count("gather_stop") != 0 || api.count("speak") != 1 {
		t.Fatal("un tono cortó la conversación")
	}
	e.process(ev(evDetection, id, result("machine")))
	if api.count("gather_stop") != 1 {
		t.Fatal("el recordatorio siguió en el buzón")
	}
	e.process(ev(evGreetingEnded, id, result("beep_detected")))
	if api.count("speak") != 2 {
		t.Fatal("no dejó el mensaje")
	}
}

// Quien ya oprimió una tecla es una persona: un veredicto tardío no toca la llamada.
func TestVoicemail_KeyBeatsLateMachine(t *testing.T) {
	e, api, _, id := detectRig(t, Config{DetectWait: 10 * time.Millisecond})
	noticeEnds(e, id)
	waitCount(t, api, "gather", 1)
	e.process(ev("call.gather.ended", id, digits("2")))
	e.process(ev(evDetection, id, result("machine")))
	if api.count("gather_stop") != 0 || api.count("gather") != 2 {
		t.Fatalf("comandos: %+v", api.all())
	}
}

// Telnyx no ordena los avisos: el veredicto puede llegar antes que «contestada».
func TestVoicemail_VerdictBeforeAnswered(t *testing.T) {
	api := &fakeAPI{}
	e := newTestEngine(t, api, &fakeApplier{}, Config{DetectVoicemail: true, DetectWait: time.Minute, BeepWait: time.Minute})
	id, err := e.PlaceCall("+573001112233", testParams)
	if err != nil {
		t.Fatal(err)
	}
	e.process(ev(evDetection, id, result("human_residence")))
	e.process(ev("call.answered", id))
	noticeEnds(e, id)
	if api.count("gather") != 1 {
		t.Fatalf("comandos: %+v", api.all())
	}
}

// Colgada en plena detección: los plazos no mandan comandos a una llamada muerta.
func TestVoicemail_HangupStopsTimers(t *testing.T) {
	e, api, _, id := detectRig(t, Config{DetectWait: 30 * time.Millisecond})
	e.process(ev("call.hangup", id))
	time.Sleep(80 * time.Millisecond)
	if api.count("gather") != 0 {
		t.Fatal("habló en una llamada colgada")
	}
}
