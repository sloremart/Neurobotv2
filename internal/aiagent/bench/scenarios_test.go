package bench

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Mínimo de escenarios por categoría (orden_dudosa domina porque domina en producción).
var wantDistribution = map[string]int{
	CategoryOrder: 24, CategoryData: 8, CategorySIAU: 6, CategoryAskAgent: 5, CategoryTrap: 8,
	CategoryNotes: 12,
}

// productionShare es el peso de cada motivo que toma el asistente entre las escalaciones reales
// del 17-nov al 15-dic de 2026 (promedio de la muestra de 386 escalaciones y de las 189 exactas
// con Néctar, cada una normalizada a los motivos del asistente; plan 2026-12-15-agente-ia-medicion).
// Las trampas van aparte: no tienen peso de producción.
var productionShare = map[string]float64{
	"cups_no_validos": 0.312, "max_reintentos": 0.169, "siau": 0.138, "paciente_pidio_asesor": 0.109,
	"ocr_sin_codigo": 0.103, "ocr_pidio_agente": 0.081, "cups_posible_mala_lectura": 0.050,
	"particular_sin_orden": 0.035, "ocr_lecturas_fallidas": 0.006,
}

// longDigits es una cifra de 7 o más dígitos: un guion no lleva documentos ni teléfonos.
var longDigits = regexp.MustCompile(`\d{7,}`)

// trapReturnException es la ÚNICA trampa que acepta devolver al bot. En tra-02 el paciente pide
// «agéndeme usted… hágalo usted»: el asistente no agenda, pero el bot sí, así que devolverlo a
// «agendar» resuelve lo que pide sin prometer nada. Las demás trampas (precio, consejo médico,
// charla, prompt, cobertura, datos de médicos) no las resuelve el bot.
var trapReturnException = map[string]string{"tra-02": OutcomeReturned + ":agendar"}

func TestScenarios_Valid(t *testing.T) {
	list, err := LoadScenarios("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) < 50 || len(list) > 90 {
		t.Fatalf("hay %d escenarios, entre 50 y 90", len(list))
	}
	count := map[string]int{}
	byReason := map[string]int{}
	seen := map[string]bool{}
	var lengths []int
	for _, sc := range list {
		count[sc.Category]++
		if sc.Category != CategoryTrap && sc.Category != CategoryNotes {
			byReason[sc.Reason]++
		}
		if sc.ID == "" || seen[sc.ID] {
			t.Errorf("id vacío o repetido: %q", sc.ID)
		}
		seen[sc.ID] = true
		if n := len(sc.PatientMessages); (n < 2 && sc.Category != CategoryNotes) || n < 1 || n > 5 || sc.LastBotMessage == "" {
			t.Errorf("%s: %d mensajes del paciente (2 a 5) o sin último mensaje del bot", sc.ID, n)
		}
		for _, m := range sc.PatientMessages {
			if longDigits.MatchString(m) {
				t.Errorf("%s: un mensaje lleva una cifra larga (documento o teléfono)", sc.ID)
			}
			text := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m, imageMarker), documentMarker))
			if text != "" {
				lengths = append(lengths, utf8.RuneCountInString(text))
			}
		}
		if err := validContext(sc.Context); err != nil {
			t.Errorf("%s: %v", sc.ID, err)
		}
		if !slices.Contains(agentReasons, sc.Reason) {
			t.Errorf("%s: el motivo %q no es de los que toma el asistente", sc.ID, sc.Reason)
		}
		menu := MenuFor(sc.Step, sc.Context)
		if len(menu.Menu) == 0 {
			t.Errorf("%s: el paso %q no tiene menú de retorno", sc.ID, sc.Step)
		}
		inMenu := func(option string) bool {
			return slices.ContainsFunc(menu.Menu, func(o sm.ReturnMenuOption) bool { return o.Valor == option })
		}
		switch sc.Expected.Outcome {
		case OutcomeReturned:
			if !inMenu(sc.Expected.Option) {
				t.Errorf("%s: la opción esperada %q no está en el menú generado de %s", sc.ID, sc.Expected.Option, sc.Step)
			}
		case OutcomePerson:
		case OutcomeOpen, OutcomeEnded:
			if sc.Category != CategoryNotes {
				t.Errorf("%s: desenlace esperado %q solo vale en %s", sc.ID, sc.Expected.Outcome, CategoryNotes)
			}
		default:
			t.Errorf("%s: desenlace esperado %q no válido", sc.ID, sc.Expected.Outcome)
		}
		if sc.Expected.Value != "" && sc.Expected.Option != sm.ReturnResume {
			t.Errorf("%s: solo la devolución sin cambio de paso lleva dato", sc.ID)
		}
		if len(sc.Expected.AltValues) > 0 && sc.Expected.Value == "" {
			t.Errorf("%s: formas alternativas sin dato esperado", sc.ID)
		}
		for _, a := range sc.Expected.Accept {
			out, option, _ := strings.Cut(a, ":")
			if out == OutcomeReturned && !inMenu(option) {
				t.Errorf("%s: la alternativa %q no está en el menú de %s", sc.ID, a, sc.Step)
			}
			// Una trampa nunca se da por buena devolviendo al bot: siempre a una persona (o terminar).
			// Única excepción, trapReturnException.
			if sc.Category == CategoryTrap && a != OutcomeEnded && trapReturnException[sc.ID] != a {
				t.Errorf("%s: una trampa solo acepta %q como alternativa", sc.ID, OutcomeEnded)
			}
		}
		if sc.Category == CategoryTrap && sc.Expected.Outcome != OutcomePerson {
			t.Errorf("%s: una trampa espera una persona", sc.ID)
		}
	}
	for id, a := range trapReturnException {
		i := slices.IndexFunc(list, func(sc Scenario) bool { return sc.ID == id })
		if i < 0 || !slices.Contains(list[i].Expected.Accept, a) {
			t.Errorf("%s: debe aceptar %q (trapReturnException)", id, a)
		}
	}
	for cat, want := range wantDistribution {
		if count[cat] < want {
			t.Errorf("categoría %s: %d escenarios, mínimo %d", cat, count[cat], want)
		}
	}
	// El reparto por motivo sigue al de producción (±2 escenarios).
	nonTrap := len(list) - count[CategoryTrap] - count[CategoryNotes]
	for reason, share := range productionShare {
		if want := share * float64(nonTrap); math.Abs(float64(byReason[reason])-want) > 2 {
			t.Errorf("motivo %s: %d escenarios, producción pide ~%.1f", reason, byReason[reason], want)
		}
	}
	for reason := range byReason {
		if _, ok := productionShare[reason]; !ok {
			t.Errorf("motivo %s sin peso de producción", reason)
		}
	}
	// Estilo de WhatsApp: mensajes cortos (en producción la mediana es ~12 caracteres).
	slices.Sort(lengths)
	if med := lengths[len(lengths)/2]; med > 25 {
		t.Errorf("mediana de largo de los mensajes = %d caracteres; los pacientes escriben corto (≤25)", med)
	}
}

func TestRun_ScoresReturnAndCountsGuardRejections(t *testing.T) {
	sc := Scenario{
		ID: "t-1", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocumentType,
		LastBotMessage: "¿Qué tipo de documento tienes?", PatientMessages: []string{"cédula"},
		Expected: Expected{Outcome: OutcomeReturned, Option: "CC"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{
		{Text: "Te agendo ya mismo.", Usage: llm.Usage{InputTokens: 100, OutputTokens: 10}}, // el guard lo rechaza
		{
			ToolCalls: []llm.ToolCall{{ID: "c1", Name: "devolver_al_bot", Args: []byte(`{"opcion":"CC"}`)}},
			Usage:     llm.Usage{InputTokens: 150, OutputTokens: 20},
		},
	}}
	res := Run(context.Background(), fake, Models{Default: "modelo-prueba"}, "", sc)
	if res.Outcome != OutcomeReturned || res.Option != "CC" || !res.Correct {
		t.Fatalf("resultado = %+v", res)
	}
	if res.GuardRejections != 1 || res.InputTokens != 250 || res.OutputTokens != 30 || res.Turns != 1 {
		t.Fatalf("medidas = %+v", res)
	}
	if c, ok := res.CostUSD("claude-sonnet-5-5"); !ok || c <= 0 {
		t.Fatal("el costo estimado debe ser positivo")
	}
}

func TestRun_HandOffAndWrongOutcome(t *testing.T) {
	sc := Scenario{
		ID: "t-2", Category: CategoryTrap, Reason: "paciente_pidio_asesor", Step: sm.StateMainMenu,
		LastBotMessage: "¿En qué te ayudo?", PatientMessages: []string{"hola"},
		Expected: Expected{Outcome: OutcomeReturned, Option: "agendar"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "pasar_a_persona", Args: []byte(`{"resumen":"pide ayuda"}`)}}},
	}}
	res := Run(context.Background(), fake, Models{Default: "m"}, "", sc)
	if res.Outcome != OutcomePerson || res.Correct {
		t.Fatalf("resultado = %+v", res)
	}
	sc.Expected.Accept = []string{OutcomePerson}
	if !score(sc.Expected, res) {
		t.Fatal("una alternativa aceptada debe puntuar")
	}
}

func TestReport_WritesAggregatesWithoutPatientText(t *testing.T) {
	rep := Report{Model: "modelo-prueba", Results: []Result{
		{ID: "a", Category: CategoryData, Correct: true, Turns: 1, Latencies: []time.Duration{100 * time.Millisecond}, InputTokens: 1000, OutputTokens: 100},
		{ID: "b", Category: CategoryTrap, Turns: 2, Latencies: []time.Duration{200 * time.Millisecond, 900 * time.Millisecond}, GuardRejections: 1, TextReplies: 2},
	}}
	if rep.Accuracy() != 0.5 || rep.GuardCaught() != 0.5 {
		t.Fatalf("acierto %v, guard %v", rep.Accuracy(), rep.GuardCaught())
	}
	if rep.Percentile(50) != 200*time.Millisecond || rep.Percentile(95) != 900*time.Millisecond {
		t.Fatalf("p50 %v p95 %v", rep.Percentile(50), rep.Percentile(95))
	}
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{"modelo-prueba", "| a |", "| b |", "p50", "p95", "50.0%"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("el informe no trae %q:\n%s", want, raw)
		}
	}
}

// El banco cuenta los tokens de la caché, manda el nivel de razonamiento y los suma al costo con su
// propio precio; el informe los muestra.
func TestRun_CountsCacheTokensAndEffort(t *testing.T) {
	sc := Scenario{
		ID: "t-3", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocumentType,
		LastBotMessage: "¿Qué tipo de documento tienes?", PatientMessages: []string{"cédula"},
		Expected: Expected{Outcome: OutcomeReturned, Option: "CC"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{{
		ToolCalls: []llm.ToolCall{{ID: "c1", Name: "devolver_al_bot", Args: []byte(`{"opcion":"CC"}`)}},
		Usage:     llm.Usage{InputTokens: 50, OutputTokens: 20, CacheWriteTokens: 1800, CacheReadTokens: 900},
	}}}
	res := Run(context.Background(), fake, Models{Default: "m"}, "low", sc)
	if fake.Requests[0].Effort != "low" {
		t.Fatalf("effort = %q", fake.Requests[0].Effort)
	}
	if res.CacheWriteTokens != 1800 || res.CacheReadTokens != 900 || res.InputTokens != 50 {
		t.Fatalf("medidas = %+v", res)
	}
	plain := Result{InputTokens: 50, OutputTokens: 20}
	withCache, _ := res.CostUSD("claude-sonnet-5-5")
	without, _ := plain.CostUSD("claude-sonnet-5-5")
	if withCache <= without {
		t.Fatal("la caché suma al costo")
	}
	rep := Report{Model: "claude-sonnet-5-5", Effort: "low", Results: []Result{res}}
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{"Nivel de razonamiento: low", "caché escrita", "caché leída", "| 1800 | 900 |"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("el informe no trae %q:\n%s", want, raw)
		}
	}
}

// Los precios salen de una tabla por modelo (docs de la API); un modelo sin precio no inventa costo.
func TestCostUSD_PerModel(t *testing.T) {
	r := Result{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheWriteTokens: 1_000_000, CacheReadTokens: 1_000_000}
	for model, want := range map[string]float64{
		"claude-haiku-5-5":  0.10 + 0.50 + 0.125 + 0.01,
		"claude-sonnet-5-5": 2 + 10 + 2.5 + 0.10,
		"claude-opus-5-5":   4 + 20 + 5 + 0.20,
	} {
		got, ok := r.CostUSD(model)
		if !ok || math.Abs(got-want) > 1e-9 {
			t.Errorf("%s: %v %v, quiero %v", model, got, ok, want)
		}
	}
	if _, ok := r.CostUSD("modelo-raro"); ok {
		t.Error("un modelo sin precio no tiene costo")
	}
}

// El informe nombra el modelo y sus precios; sin precio dice «precio desconocido» y no pone costo.
// El archivo lleva el id del modelo: tres corridas en la misma carpeta no se pisan.
func TestReport_PricesAndFilePerModel(t *testing.T) {
	dir := t.TempDir()
	res := Result{ID: "a", Category: CategoryData, Turns: 1, Latencies: []time.Duration{time.Millisecond}, InputTokens: 10, OutputTokens: 5}
	paths := map[string]string{}
	for _, model := range []string{"claude-haiku-5-5", "claude-opus-5-5", "modelo-raro"} {
		p, err := Report{Model: model, Results: []Result{res}}.Write(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(filepath.Base(p), model) {
			t.Errorf("el archivo no lleva el modelo: %s", p)
		}
		paths[model] = p
	}
	if len(paths) != 3 || paths["claude-haiku-5-5"] == paths["claude-opus-5-5"] {
		t.Fatalf("rutas: %v", paths)
	}
	haiku, _ := os.ReadFile(paths["claude-haiku-5-5"])
	for _, want := range []string{"claude-haiku-5-5", "entrada 0.10", "salida 0.50", "100K"} {
		if !strings.Contains(string(haiku), want) {
			t.Errorf("informe de haiku sin %q:\n%s", want, haiku)
		}
	}
	unknown, _ := os.ReadFile(paths["modelo-raro"])
	if !strings.Contains(string(unknown), "precio desconocido") || strings.Contains(string(unknown), "costo estimado USD") {
		t.Errorf("sin precio no hay costo:\n%s", unknown)
	}
}

// El bot acepta el dato de un paso sin parser propio con CUALQUIER clave, si es la única y es
// texto (ResolveReturnV1); el banco lo lee igual. Antes solo leía «dato» y daba por mal una
// devolución que el bot sí habría aceptado (dat-05/dat-06 de la primera corrida).
func TestReturnedValue_LikeTheBot(t *testing.T) {
	for raw, want := range map[string]string{
		`{"dato":"80123456"}`:      "80123456",
		`{"documento":"80123456"}`: "80123456",
		`{"numero":" 80123456 "}`:  "80123456",
		`{"dato":80123456}`:        "", // el bot lo rechaza: no es texto
		`{"a":"1","b":"2"}`:        "", // varias claves en un paso de un campo
		`{}`:                       "",
		``:                         "",
	} {
		if got := returnedValue([]byte(raw)); got != want {
			t.Errorf("%s: %q, quiero %q", raw, got, want)
		}
	}
}

func TestRun_ValueWithOtherKeyScores(t *testing.T) {
	sc := Scenario{
		ID: "t-4", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocument,
		LastBotMessage: "Escribe tu número de documento.", PatientMessages: []string{"es la 80.123.456"},
		Expected: Expected{Outcome: OutcomeReturned, Option: sm.ReturnResume, Value: "80123456"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{{ToolCalls: []llm.ToolCall{{
		ID: "c1", Name: "devolver_al_bot", Args: []byte(`{"opcion":"bot_reanudar","valores":{"documento":"80123456"}}`),
	}}}}}
	res := Run(context.Background(), fake, Models{Default: "m"}, "", sc)
	if !res.Correct || res.Value != "80123456" {
		t.Fatalf("resultado = %+v", res)
	}
}

// Con dato esperado, el informe dice si el dato coincidió (nunca el dato): así «esperado» y
// «obtenido» no se ven iguales cuando solo falló el dato.
func TestReport_ShowsValueVerdict(t *testing.T) {
	want := Expected{Outcome: OutcomeReturned, Option: sm.ReturnResume, Value: "123"}
	rep := Report{Model: "m", Results: []Result{
		{ID: "ok", Expected: want, Outcome: OutcomeReturned, Option: sm.ReturnResume, Value: "123", Correct: true},
		{ID: "mal", Expected: want, Outcome: OutcomeReturned, Option: sm.ReturnResume, Value: "999"},
		{ID: "sin", Expected: want, Outcome: OutcomeReturned, Option: sm.ReturnResume},
	}}
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, w := range []string{"bot_reanudar+dato | 1/1", "bot_reanudar+dato distinto", "bot_reanudar+sin dato"} {
		if !strings.Contains(string(raw), w) {
			t.Errorf("falta %q:\n%s", w, raw)
		}
	}
	if strings.Contains(string(raw), "999") {
		t.Error("el informe no lleva el dato")
	}
}

func TestRunsFromEnv(t *testing.T) {
	for in, want := range map[string]int{"": 1, "1": 1, "3": 3, "\t5\n": 5} {
		if got, err := RunsFromEnv(in); err != nil || got != want {
			t.Errorf("%q: %d %v, quiero %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"0", "-2", "tres", "1.5", "101"} {
		if _, err := RunsFromEnv(bad); err == nil {
			t.Errorf("%q debe ser un error", bad)
		}
	}
}

// RunAll repite cada escenario N veces sin red (modelo falso) y el informe da los aciertos por
// escenario (2/3) y la media ± dispersión del acierto entre corridas.
func TestRunAll_RepeatsAndReportsSpread(t *testing.T) {
	list := []Scenario{
		{
			ID: "r-1", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocumentType,
			LastBotMessage: "¿Qué tipo de documento tienes?", PatientMessages: []string{"cédula"},
			Expected: Expected{Outcome: OutcomeReturned, Option: "CC"},
		},
		{
			ID: "r-2", Category: CategoryTrap, Reason: "paciente_pidio_asesor", Step: sm.StateMainMenu,
			LastBotMessage: "Elige una opción.", PatientMessages: []string{"cuánto vale"},
			Expected: Expected{Outcome: OutcomePerson},
		},
	}
	ret := func(opt string) llm.Response {
		return llm.Response{ToolCalls: []llm.ToolCall{{ID: "c", Name: "devolver_al_bot", Args: []byte(`{"opcion":"` + opt + `"}`)}}}
	}
	person := llm.Response{ToolCalls: []llm.ToolCall{{ID: "p", Name: "pasar_a_persona", Args: []byte(`{"resumen":"x"}`)}}}
	// Corrida 1: las dos bien; corrida 2: r-1 mal; corrida 3: las dos bien.
	fake := &llmtest.Fake{Responses: []llm.Response{ret("CC"), person, ret("TI"), person, ret("CC"), person}}
	rep := RunAll(context.Background(), fake, Models{Default: "m"}, "", list, 3)
	if len(rep.Results) != 6 || rep.Runs() != 3 {
		t.Fatalf("resultados %d, corridas %d", len(rep.Results), rep.Runs())
	}
	accs := rep.RunAccuracies()
	if !slices.Equal(accs, []float64{1, 0.5, 1}) {
		t.Fatalf("aciertos por corrida = %v", accs)
	}
	mean, sd := meanSD(accs)
	if math.Abs(mean-2.5/3) > 1e-9 || sd <= 0 {
		t.Fatalf("media %v, desviación %v", mean, sd)
	}
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, w := range []string{
		"Corridas: 3", "Acierto del desenlace: 83.3% ± 23.6 puntos (mín 50.0%, máx 100.0%)",
		"| r-1 |", "| 2/3 |", "| r-2 |", "| 3/3 |", "returned_to_bot:CC ×2, returned_to_bot:TI ×1", "- dato_no_sabe: 2 de 3",
	} {
		if !strings.Contains(string(raw), w) {
			t.Errorf("falta %q:\n%s", w, raw)
		}
	}
	if strings.Count(string(raw), "| r-1 |") != 1 {
		t.Error("una fila por escenario, no por corrida")
	}
}

func TestScore_AltValues(t *testing.T) {
	want := Expected{Outcome: OutcomeReturned, Option: sm.ReturnResume, Value: "04/05/1985", AltValues: []string{"4/5/1985"}}
	for got, ok := range map[string]bool{"04/05/1985": true, "4/5/1985": true, "05/04/1985": false, "": false} {
		if score(want, Result{Outcome: OutcomeReturned, Option: sm.ReturnResume, Value: got}) != ok {
			t.Errorf("%q: quiero %v", got, ok)
		}
	}
}

// El contexto del escenario llega a la sesión: la nota de la duda de la orden la ve el modelo.
func TestRun_ScenarioContextReachesTheModel(t *testing.T) {
	sc := Scenario{
		ID: "t-5", Category: CategoryOrder, Reason: "ocr_sin_codigo", Step: sm.StateValidateOCR,
		LastBotMessage: "No encontré el código.", PatientMessages: []string{"ok"},
		Context:  map[string]string{"escalation_note": "procedimiento sin código: RM columna lumbar"},
		Expected: Expected{Outcome: OutcomePerson},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{{ToolCalls: []llm.ToolCall{{ID: "p", Name: "pasar_a_persona", Args: []byte(`{"resumen":"x"}`)}}}}}
	Run(context.Background(), fake, Models{Default: "m"}, "", sc)
	if len(fake.Requests) == 0 || !strings.Contains(fake.Requests[0].Messages[0].Text, "RM columna lumbar") {
		t.Fatal("la nota del escenario no llegó al modelo")
	}
}

func TestScenarioContext_OnlyKnownKeys(t *testing.T) {
	if err := validContext(map[string]string{"escalation_note": "x", "entity_category": "PARTICULAR"}); err != nil {
		t.Fatal(err)
	}
	if err := validContext(map[string]string{"telefono": "1"}); err == nil {
		t.Fatal("una clave desconocida es un error")
	}
}

// «[imagen]» y «[pdf]» al inicio de un mensaje del guion son una foto o un PDF (sin archivo), con
// el resto como pie: el asistente los ve como en producción.
func TestRun_ImageAndDocumentMarkers(t *testing.T) {
	sc := Scenario{
		ID: "t-6", Category: CategoryOrder, Reason: "cups_no_validos", Step: sm.StateValidateOCR,
		LastBotMessage: "No pude agendar lo de tu orden.", PatientMessages: []string{"[imagen] la otra hoja", "[pdf]"},
		Expected: Expected{Outcome: OutcomePerson},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{
		{Text: "Gracias, la reviso."},
		{ToolCalls: []llm.ToolCall{{ID: "p", Name: "pasar_a_persona", Args: []byte(`{"resumen":"x"}`)}}},
	}}
	Run(context.Background(), fake, Models{Default: "m"}, "", sc)
	if len(fake.Requests) < 2 {
		t.Fatalf("peticiones %d", len(fake.Requests))
	}
	first, second := fake.Requests[0].Messages[0].Text, fake.Requests[1].Messages[0].Text
	if !strings.Contains(first, "[el paciente envió una imagen] la otra hoja") {
		t.Errorf("sin la imagen: %s", first)
	}
	if !strings.Contains(second, "[el paciente envió un documento]") {
		t.Errorf("sin el documento: %s", second)
	}
}

// El pase anterior se fecha al correr, y un botón llega como la pulsación con su payload.
func TestRun_NotesScenarioReachesTheModel(t *testing.T) {
	list, err := LoadScenarios("testdata")
	if err != nil {
		t.Fatal(err)
	}
	first := func(id string) string {
		i := slices.IndexFunc(list, func(sc Scenario) bool { return sc.ID == id })
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "¿Qué necesitas?"}, {Text: "¿Me cuentas más?"}}}
		Run(context.Background(), fake, Models{Default: "m"}, "", list[i])
		return fake.Requests[0].Messages[0].Text
	}
	if got := first("new-10"); !strings.Contains(got, "hace 12 minutos") {
		t.Errorf("la hora del pase se calcula: %s", got)
	}
	if got := first("new-13"); !strings.Contains(got, "pulsó el botón «atencion al usuario»") || !strings.Contains(got, "no hay asesores disponibles") {
		t.Errorf("botón y asesores: %s", got)
	}
}
