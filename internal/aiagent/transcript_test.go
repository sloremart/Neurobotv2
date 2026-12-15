package aiagent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

func TestTranscript_RoundTripKeepsLast20(t *testing.T) {
	var tr transcript
	for i := 0; i < 25; i++ {
		tr = tr.add(rolePatient, strings.Repeat("x", i+1))
	}
	if len(tr) != maxTranscriptEntries {
		t.Fatalf("entradas = %d, quiero %d", len(tr), maxTranscriptEntries)
	}
	if tr[0].Text != strings.Repeat("x", 6) {
		t.Fatalf("debe conservar las últimas: primera = %q", tr[0].Text)
	}
	sess := &session.Session{}
	sess.SetContext(sm.CtxAIAgentTranscript, tr.encode())
	back := loadTranscript(sess)
	if len(back) != maxTranscriptEntries || back[19].Text != tr[19].Text || back[19].Role != rolePatient {
		t.Fatalf("ida y vuelta distinta: %#v", back[19])
	}
}

func TestTranscript_TextCappedAt1000Runes(t *testing.T) {
	tr := transcript(nil).add(roleBot, strings.Repeat("ñ", 1500))
	if n := utf8.RuneCountInString(tr[0].Text); n != maxTranscriptRunes {
		t.Fatalf("runas = %d, quiero %d", n, maxTranscriptRunes)
	}
}

func TestTranscript_BrokenOrMissingIsEmpty(t *testing.T) {
	sess := &session.Session{}
	if got := loadTranscript(sess); len(got) != 0 {
		t.Fatalf("sin clave: %#v", got)
	}
	sess.SetContext(sm.CtxAIAgentTranscript, "{roto")
	if got := loadTranscript(sess); len(got) != 0 {
		t.Fatalf("JSON roto: %#v", got)
	}
}

func TestTranscript_EmptyTextSkipped(t *testing.T) {
	if tr := transcript(nil).add(rolePatient, "   "); len(tr) != 0 {
		t.Fatalf("un texto vacío no entra: %#v", tr)
	}
}
