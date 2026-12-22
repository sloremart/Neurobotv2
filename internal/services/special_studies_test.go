package services

import (
	"context"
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
		{"sueno con casilla", repo(map[string]*domain.Procedure{"891704": on}), "891704", false},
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
		{"891901", 1, "VIDEOTELEMETRIA", "POR 12 HRS", 12, "observaciones"},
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
		{"891901", 1, "VIDEOTELEMETRIA", "DURACIÓN: 12 HORAS", 12, "observaciones"},
		{"891901", 1, "VIDEOTELEMETRIA", "AMB, 12 HORAS", 12, "observaciones"},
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
