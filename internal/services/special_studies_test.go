package services

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func TestSpecialBase(t *testing.T) {
	cases := map[string]string{
		"891402PED": "891402",
		"891901-12": "891901",
		"890274":    "890274",
		"891401-1":  "891401",
	}
	for in, want := range cases {
		if got := SpecialBase(in); got != want {
			t.Errorf("SpecialBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSpecialStudyClassification(t *testing.T) {
	if !IsSpecialStudy("891704") || IsSpecialStudy("891804") || !IsSpecialStudy("891402PED") {
		t.Error("IsSpecialStudy mal clasificado")
	}
	if IsEEG("891901-12") || !IsEEG("891402PED") || !IsEEG("891401") {
		t.Error("IsEEG mal clasificado")
	}
}

func TestSpecialStudyBookable(t *testing.T) {
	ctx := context.Background()
	repo := func(procs map[string]*domain.Procedure) *mockProcRepo { return &mockProcRepo{procs: procs} }
	on := &domain.Procedure{IsActive: true, BotSchedules: true}
	noBox := &domain.Procedure{IsActive: true}
	inactive := &domain.Procedure{IsActive: false, BotSchedules: true}

	cases := []struct {
		name string
		r    *mockProcRepo
		code string
		want bool
	}{
		{"base activa con casilla", repo(map[string]*domain.Procedure{"891402": on}), "891402", true},
		{"variante PED usa la base", repo(map[string]*domain.Procedure{"891402": on}), "891402PED", true},
		{"base sin casilla", repo(map[string]*domain.Procedure{"891402": noBox}), "891402", false},
		{"base inactiva", repo(map[string]*domain.Procedure{"891402": inactive}), "891402", false},
		{"solo la variante con sufijo tiene casilla", repo(map[string]*domain.Procedure{"891402": noBox, "891402-1": on}), "891402-1", false},
		{"sin fila", repo(nil), "891402", false},
		{"no especial", repo(map[string]*domain.Procedure{"883101": on}), "883101", false},
	}
	for _, c := range cases {
		if got := SpecialStudyBookable(ctx, c.r, c.code); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSpecialStudyBlocked(t *testing.T) {
	ctx := context.Background()
	r := &mockProcRepo{}
	if code, blocked := SpecialStudyBlocked(ctx, r, []string{"883101", "891704"}); !blocked || code != "891704" {
		t.Errorf("got (%q,%v)", code, blocked)
	}
	if code, blocked := SpecialStudyBlocked(ctx, r, []string{"883101"}); blocked || code != "" {
		t.Errorf("got (%q,%v)", code, blocked)
	}
}

type findByCodeFunc func(context.Context, string) (*domain.Procedure, error)

func (f findByCodeFunc) FindByCode(ctx context.Context, code string) (*domain.Procedure, error) {
	return f(ctx, code)
}

// La preparación y la dirección de una cita con sufijo salen de la fila base solo si el bot agenda ese estudio;
// con la casilla apagada, del código tal cual, como siempre (la preparación es un mensaje que se cobra).
func TestPrepRow_BaseOnlyWithCheckbox(t *testing.T) {
	for _, on := range []bool{true, false} {
		repo := findByCodeFunc(func(_ context.Context, code string) (*domain.Procedure, error) {
			if code == "891901" || code == "891402" || code == "883101" {
				return &domain.Procedure{Code: code, Preparation: "prep", BotSchedules: on}, nil
			}
			return nil, nil
		})
		for code, want := range map[string]bool{"891901-12": on, "891402-1": on, "891901": true, "883101": true} {
			p, err := PrepRow(context.Background(), repo, code)
			if err != nil || (p != nil) != want {
				t.Errorf("casilla %v, %s: %+v %v", on, code, p, err)
			}
		}
	}
}

// La duración de un video sale de lo que dice la orden y nunca se supone: horas de ayuno o de sueño no
// cuentan, y dos duraciones distintas o un rango son un conflicto.
func TestVideoHours(t *testing.T) {
	cases := []struct {
		code       string
		quantity   int
		name, obs  string
		wantHours  int
		wantSource string
	}{
		{"891901-12", 1, "VIDEOTELEMETRIA", "", 12, "codigo"},
		{"891901-12", 12, "VIDEOTELEMETRIA", "", 12, "codigo"},
		{"891901", 12, "VIDEOTELEMETRIA", "", 12, "cantidad"},
		{"891901", 72, "VIDEOTELEMETRIA", "", 72, "cantidad"},
		{"891901", 1, "MONITORIZACIÓN ELECTROENCEFALOGRAFICA POR VIDEO Y RADIO 12 HORAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA DE 6 HORAS", "", 6, "nombre"},
		{"891901", 1, "Monitoreo EEG 24h", "", 24, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA 12 (DOCE) HORAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA", "POR 12 HRS", 0, "observaciones"},
		{"891901", 12, "VIDEOTELEMETRIA 12 HORAS", "", 12, "cantidad"},
		{"891901", 12, "VIDEOTELEMETRIA", "AYUNO 8 HORAS", 12, "cantidad"},
		{"891901", 1, "VIDEOTELEMETRIA 12 HORAS", "AYUNO 6 HORAS", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA", "AYUNO 6 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "Ayuno de mínimo 6 horas", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "6 HORAS DE AYUNO", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "LLEGAR 4 HORAS ANTES", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "PRIVACIÓN DE SUEÑO 24 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "DORMIR MAXIMO 4 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "MEDICAMENTO CADA 12 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA DE 12 A 24 HORAS", "", 0, "conflicto"},
		{"891901", 1, "VIDEOTELEMETRIA 6-12 HORAS", "", 0, "conflicto"},
		{"891901", 12, "VIDEOTELEMETRIA 6 HORAS", "", 0, "conflicto"},
		{"891901", 1, "VIDEOTELEMETRIA DOCE HORAS", "", 0, "ninguna"},
		// Formas corrientes de escribir la duración.
		{"891901", 1, "VIDEOTELEMETRIA DOCE (12) HORAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA (12) HORAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA 12-HORAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA X 12 HRAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA", "DURACIÓN: 12 HORAS", 0, "observaciones"},
		{"891901", 1, "VIDEOTELEMETRIA", "AMB, 12 HORAS", 0, "observaciones"},
		// Las observaciones nunca bastan solas (ahí van medicamentos y síntomas), pero sí contradicen.
		{"891901", 1, "VIDEOTELEMETRIA", "LEVETIRACETAM 500 MG, 12 H", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "AYUNO. 4 HORAS", 0, "ninguna"},
		{"891901", 12, "VIDEOTELEMETRIA", "POR 24 HORAS", 0, "conflicto"},
		{"891901", 1, "VIDEOTELEMETRIA, 12 HORAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA. EN AYUNAS, 6 HORAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA POR CRISIS NOCTURNAS DE 4 HORAS DE EVOLUCION", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA CLOBAZAM 10 MG 12 H", "", 0, "ninguna"},
		{"891901", 1, "6 HORAS DIURNAS Y 6 HORAS NOCTURNAS VIDEOTELEMETRIA", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA 2,4 HORAS", "", 0, "ninguna"},
		{"891901", 1, "PREVIO AYUNO, VIDEOTELEMETRIA 12 HORAS", "", 12, "nombre"},
		{"891901", 1, "VIDEOTELEMETRIA 12 HORAS\nAYUNO\n6 HORAS EN AYUNAS", "", 12, "nombre"},
		// Horas de otra cosa: nunca una duración.
		{"891901", 1, "VIDEOTELEMETRIA", "6 HORAS EN AYUNAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "NO COMER 6 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "AYUNO MINIMO DE POR LO MENOS 6 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "LEVETIRACETAM 500 MG C/12 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "TRASNOCHAR 24 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "RESULTADO EN 24 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "CRISIS EN LAS ULTIMAS 72 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "PRESENTARSE A LAS 6 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "10:12 HORAS", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "EDAD 24 H", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA CON AYUNO DE 6 HORAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA CONTROL EN 72 HORAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA CADA 12 HORAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA HASTA 24 HORAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA 24 HORAS POR 3 DIAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA 124 HORAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA CON PRIVACION DE SUEÑO 12 HORAS", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "1 HORA", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA 6 Y 12 HORAS", "", 0, "conflicto"},
		{"891901", 1, "VIDEOTELEMETRIA 24 HORAS X 2", "", 0, "ninguna"},
		{"891901", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
		{"891901", 0, "VIDEOTELEMETRIA", "", 0, "ninguna"},
		{"891901-1", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
		{"891901PED", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
		{"891901-8", 1, "VIDEOTELEMETRIA", "", 0, "conflicto"},
		{"891901", 2, "VIDEOTELEMETRIA", "", 0, "conflicto"},
	}
	for _, c := range cases {
		hours, source := VideoHours(CUPSEntry{Code: c.code, Quantity: c.quantity, Name: c.name, Observations: c.obs})
		if hours != c.wantHours || source != c.wantSource {
			t.Errorf("VideoHours(%s x%d, %q, %q) = %d, %s; want %d, %s", c.code, c.quantity, c.name, c.obs, hours, source, c.wantHours, c.wantSource)
		}
	}
}

func TestIsVideo(t *testing.T) {
	for code, want := range map[string]bool{"891901": true, "891901-12": true, "891901PED": true, "891402": false, "891704": false, "": false} {
		if got := IsVideo(code); got != want {
			t.Errorf("IsVideo(%q) = %v, want %v", code, got, want)
		}
	}
}

func TestNormalizeVideoEntries(t *testing.T) {
	video := func(code string, qty int, name string) CUPSEntry {
		return CUPSEntry{Code: code, Quantity: qty, Name: name}
	}
	eeg := CUPSEntry{Code: "891402", Quantity: 1, Name: "ELECTROENCEFALOGRAMA"}
	rm := CUPSEntry{Code: "883101", Quantity: 2, Name: "RM CEREBRO"}
	cases := []struct {
		name string
		in   []CUPSEntry
		want []string // código×cantidad
	}{
		{"la misma orden en dos fotos", []CUPSEntry{video("891901-12", 1, "VIDEOTELEMETRIA"), video("891901", 12, "VIDEOTELEMETRIA")}, []string{"891901-12×1"}},
		{"dos duraciones", []CUPSEntry{video("891901", 12, ""), video("891901", 6, "")}, []string{"891901-12×1", "891901-6×1"}},
		{"con y sin horas", []CUPSEntry{video("891901", 12, ""), video("891901", 1, "")}, []string{"891901-12×1", "891901×1"}},
		{"sin horas intacto", []CUPSEntry{video("891901PED", 1, "")}, []string{"891901PED×1"}},
		{"lo demás intacto y en orden", []CUPSEntry{rm, video("891901", 6, ""), eeg}, []string{"883101×2", "891901-6×1", "891402×1"}},
		// Dos datos que no coinciden no son una duración: el código no puede quedar como si lo fuera.
		{"conflicto", []CUPSEntry{video("891901-12", 1, "VIDEOTELEMETRIA 6 HORAS")}, []string{"891901×1"}},
	}
	show := func(cups []CUPSEntry) []string {
		var out []string
		for _, c := range cups {
			out = append(out, fmt.Sprintf("%s×%d", c.Code, c.Quantity))
		}
		return out
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			once := NormalizeVideoEntries(c.in)
			if got := show(once); !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			if got := show(NormalizeVideoEntries(once)); !slices.Equal(got, c.want) {
				t.Fatalf("dos veces: got %v, want %v", got, c.want)
			}
		})
	}
}

// Un conflicto no se arregla solo: VALIDATE_OCR cambia el nombre por el del catálogo y, al revalidar con otra
// página, la cantidad que queda no puede pasar por la duración.
func TestNormalizeVideoEntries_ConflictStaysUnclear(t *testing.T) {
	once := NormalizeVideoEntries([]CUPSEntry{{Code: "891901", Quantity: 12, Name: "VIDEOTELEMETRIA 6 HORAS"}})
	once[0].Name = "VIDEOTELEMETRIA"
	if got := NormalizeVideoEntries(once); got[0].Code != "891901" {
		t.Fatalf("el conflicto se volvió duración: %+v", got)
	}
}

// Si una de las dos lecturas del mismo video pide sedación, la línea que queda también.
func TestNormalizeVideoEntries_KeepsSedation(t *testing.T) {
	got := NormalizeVideoEntries([]CUPSEntry{{Code: "891901", Quantity: 12}, {Code: "891901-12", Quantity: 1, IsSedated: true}})
	if len(got) != 1 || !got[0].IsSedated {
		t.Fatalf("got %+v", got)
	}
}

func TestCatalogCode(t *testing.T) {
	for in, want := range map[string]string{
		"891901-12": "891901", "891901PED": "891901", "891402-1": "891402", "891704PED": "891704", "891509-8": "891509-8",
	} {
		if got := CatalogCode(in); got != want {
			t.Errorf("CatalogCode(%q) = %q, want %q", in, got, want)
		}
	}
}

// Un video es agendable con 4, 6, 12 o 24 horas y la casilla en su fila BASE activa; nada más cuenta.
func TestSpecialStudyBookable_Video(t *testing.T) {
	ctx := context.Background()
	on := &domain.Procedure{IsActive: true, BotSchedules: true}
	marked := &mockProcRepo{procs: map[string]*domain.Procedure{"891901": on}}
	for code, want := range map[string]bool{
		"891901-4": true, "891901-6": true, "891901-12": true, "891901-24": true,
		"891901-48": false, "891901-72": false,
		"891901": false, "891901-1": false, "891901PED": false, "891901-8": false,
	} {
		if got := SpecialStudyBookable(ctx, marked, code); got != want {
			t.Errorf("%s: got %v, want %v", code, got, want)
		}
	}
	for name, base := range map[string]*domain.Procedure{
		"sin casilla": {IsActive: true}, "inactiva": {BotSchedules: true},
	} {
		repo := &mockProcRepo{procs: map[string]*domain.Procedure{"891901": base, "891901-12": on}}
		if SpecialStudyBookable(ctx, repo, "891901-12") {
			t.Errorf("base %s: no debía ser agendable aunque la fila con horas esté marcada", name)
		}
	}
}

func TestVideoName(t *testing.T) {
	const base = "MONITORIZACIÓN ELECTROENCEFALOGRAFICA POR VIDEO Y RADIO"
	for in, want := range map[string]string{
		base:                      base + " (12 horas)",
		base + " (12 horas)":      base + " (12 horas)",
		base + " 12 HORAS":        base + " (12 horas)",
		base + " 6 (SEIS) HORAS ": base + " (12 horas)",
	} {
		if got := VideoName(in, 12); got != want {
			t.Errorf("VideoName(%q, 12) = %q, want %q", in, got, want)
		}
	}
	// Sin duración el nombre no puede decir una: al revalidar se leería como la de la orden.
	if got := VideoName(base+" 12 HORAS", 0); got != base {
		t.Errorf("sin horas: %q", got)
	}
}

// SIESA cuenta un video de 12 horas como 12 en el tope MRC: el bot pide lo mismo. Los demás CUPS no cambian.
func TestMRCGroupDemands_Video(t *testing.T) {
	for _, c := range []struct {
		cup  CUPSEntry
		want int
	}{
		{CUPSEntry{Code: "891901-12", Quantity: 1}, 12},
		{CUPSEntry{Code: "891901-24", Quantity: 1}, 24},
		{CUPSEntry{Code: "891901-6", Quantity: 1}, 6},
		{CUPSEntry{Code: "891901", Quantity: 1}, 1},
		{CUPSEntry{Code: "891402", Quantity: 1}, 1},
		{CUPSEntry{Code: "891509", Quantity: 8}, 8},
		{CUPSEntry{Code: "891509-8", Quantity: 1}, 1},
	} {
		got := MRCGroupDemands([]CUPSEntry{c.cup})
		if len(got) != 1 || got[0].Quantity != c.want {
			t.Errorf("%s×%d: got %+v, want %d", c.cup.Code, c.cup.Quantity, got, c.want)
		}
	}
}

// Cada estudio de sueño tiene su casilla, y sus variantes siguen a la fila base.
func TestSpecialStudyBookable_Sleep(t *testing.T) {
	on := &domain.Procedure{IsActive: true, BotSchedules: true}
	for name, c := range map[string]struct {
		procs map[string]*domain.Procedure
		code  string
		want  bool
	}{
		"su casilla":              {map[string]*domain.Procedure{"891704": on}, "891704", true},
		"solo la del otro":        {map[string]*domain.Procedure{"891704": on, "891703": {IsActive: true}}, "891703", false},
		"-1 sigue a la base":      {map[string]*domain.Procedure{"891704": on}, "891704-1", true},
		"PED sigue a la base":     {map[string]*domain.Procedure{"891703": on}, "891703PED", true},
		"solo la fila con sufijo": {map[string]*domain.Procedure{"891704": {IsActive: true}, "891704-1": on}, "891704-1", false},
		"inactiva":                {map[string]*domain.Procedure{"891704": {BotSchedules: true}}, "891704", false},
	} {
		if got := SpecialStudyBookable(context.Background(), &mockProcRepo{procs: c.procs}, c.code); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
	for code, want := range map[string]string{"891704-1": "891704", "891703PED": "891703"} {
		if got := CatalogCode(code); got != want {
			t.Errorf("CatalogCode(%s) = %s, want %s", code, got, want)
		}
	}
}

// La polisomnografía y la titulación de CPAP difieren en un dígito: el nombre leído decide si hay duda.
func TestSleepNameConflict(t *testing.T) {
	for _, c := range []struct {
		code, name, obs string
		want            bool
	}{
		{"891704", "POLISOMNOGRAFIA", "", false},
		{"891704", "POLISOMNOGRAMA EN TITULACIÓN CPAP", "", true},
		{"891704", "Estudio con presión  positiva", "", true},
		{"891704", "POLISOMNOGRAFIA CON BIPAP", "", true},
		{"891704", "POLISOMNOGRAFIA CON C-PAP", "", true},
		{"891704", "POLISOMNOGRAFIA", "titulación CPAP", true},
		{"891704PED", "POLISOMNOGRAFIA CPAP", "", true},
		{"891703", "TITULACION DE DISPOSITIVO", "", false},
		{"891703", "POLISOMNOGRAFIA CON CPAP", "", false},
		{"891703", "POLISOMNOGRAFIA", "", true},
		{"891704", "", "titulación CPAP", true},
		{"891704", "", "", false},
		{"891704", "POLISOMNOGRAFIA CON PRESION AÉREA POSITIVA", "", true},
		{"891704", "POLISOMNOGRAFIA PRESIÓN CONTINUA", "", true},
		{"891704", "POLISOMNOGRAFIA PRESION-POSITIVA", "", true},
		{"891704", "POLISOMNOGRAFIA CON C PAP", "", true},
		{"891703", " ", "", false},
		{"891402", "ELECTROENCEFALOGRAMA CPAP", "", false},
	} {
		if got := SleepNameConflict(c.code, c.name, c.obs); got != c.want {
			t.Errorf("%s «%s» [%s]: got %v, want %v", c.code, c.name, c.obs, got, c.want)
		}
	}
}

// Un estudio de sueño es un solo cupo en su propia cita, aunque la fila del catálogo diga más.
func TestGroupByService_SleepOneSpace(t *testing.T) {
	repo := &mockProcRepo{procs: map[string]*domain.Procedure{
		"891704": {Code: "891704", Name: "POLISOMNOGRAFIA", IsActive: true, BotSchedules: true, RequiredSpaces: 4},
	}}
	groups, err := GroupByServiceFromDB(context.Background(), []CUPSEntry{{Code: "891704", Quantity: 1}}, repo)
	if err != nil || len(groups) != 1 || groups[0].Espacios != 1 || groups[0].ServiceType != SpecialStudyServiceType {
		t.Fatalf("got %+v, err=%v", groups, err)
	}
}
