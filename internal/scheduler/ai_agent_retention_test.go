package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
)

type fakeTranscriptPurger struct {
	cutoff time.Time
	calls  int
	n      int64
	err    error
}

func (f *fakeTranscriptPurger) PurgeTranscripts(_ context.Context, cutoff time.Time) (int64, error) {
	f.calls++
	f.cutoff = cutoff
	return f.n, f.err
}

func TestPurgeAIAgentTranscripts_Cutoff(t *testing.T) {
	f := &fakeTranscriptPurger{n: 7}
	tasks := &Tasks{AIAgentTranscripts: f, Cfg: &config.Config{AIAgentTranscriptDays: 30}}
	if err := tasks.purgeAIAgentTranscripts(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := time.Now().AddDate(0, 0, -30)
	if f.calls != 1 || f.cutoff.Sub(want).Abs() > time.Second {
		t.Fatalf("corte %v, esperado %v (llamadas %d)", f.cutoff, want, f.calls)
	}
}

func TestPurgeAIAgentTranscripts_NilPurgerAndError(t *testing.T) {
	if err := (&Tasks{}).purgeAIAgentTranscripts(context.Background()); err != nil {
		t.Fatalf("sin purgador no es error: %v", err)
	}
	f := &fakeTranscriptPurger{err: errors.New("boom")}
	if err := (&Tasks{AIAgentTranscripts: f}).purgeAIAgentTranscripts(context.Background()); err == nil {
		t.Fatal("un error de la base debe reportarse")
	}
	// Sin Cfg se usan los 30 días por defecto.
	if d := time.Since(f.cutoff); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Fatalf("corte por defecto: %v", f.cutoff)
	}
}

func TestRegisterAll_IncludesAIAgentTranscriptRetention(t *testing.T) {
	s := NewScheduler(time.UTC)
	(&Tasks{}).RegisterAll(s)
	for _, task := range s.tasks {
		if task.Name == "ai_agent_transcript_retention" {
			if task.Hour != 2 || task.Minute != 40 || task.Weekdays != nil || task.Catchup != CatchupNighttime {
				t.Fatalf("02:40 todos los días y catch-up nocturno: %+v", task)
			}
			return
		}
	}
	t.Fatal("falta la tarea ai_agent_transcript_retention")
}
