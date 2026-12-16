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
