package statemachine

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// En la ocupación, ante la duda se pide una persona; es la respuesta solo con una marca clara.
func TestEscalationKeywords_OccupationDoubtEscalates(t *testing.T) {
	escalates := func(state, text string) bool {
		_, handled := EscalationKeywordsInterceptor()(context.Background(), newSess(state), bird.InboundMessage{ID: "m", Text: text})
		return handled
	}
	for _, text := range []string{
		"necesito a un asesor", "quiero contactar a un asesor", "me puede atender un asesor", "me regala un asesor",
		"que me llame un asesor", "páseme a un asesor", "contácteme con un asesor", "estoy esperando al asesor",
		"quiero hablar directamente con un asesor", "sí, un asesor", "no entiendo, un asesor", "asesor urgente",
		"kiero un asesor", "nesesito un asesor", "asesor porfavor", "asesor porfis", "me urge una asesora",
		"quiero un asesor de seguros",
		// Otras.
		"asesor de la clínica", "asesor en línea", "un asesor de carne y hueso", "asesora de citas por favor", "¿con quién hablo? asesor",
		"no sé qué poner, asesor", "soy pensionada, necesito un asesor", "soy docente y quiero que me ayude un asesor",
		"soy asesora comercial pero quiero hablar con un agente", "páseme con el asesor comercial", "mejor un humano",
		"Buenas tardes, asesora", "cómo hago para hablar con un asesor", "¿hay algún agente de citas?", "ya les dije, asesor",
		"un asesor comercial que me ayude", "asesor en este momento", "me comunica con un asesor de ventas", "asesor ya",
		"no tengo trabajo, un asesor", "podrían enviarme un asesor", "asesor de verdad",
		"ocupo un asesor de ventas", "quero un asesor de ventas", "hola, con un asesor de seguros", "me colabora un asesor comercial",
		"la asesora de facturación", "asesor en español", "asesora comercial por favor", "un agente de ventas",
	} {
		if !escalates(StateRegOccupation, text) {
			t.Errorf("%q pide una persona", text)
		}
	}
	for _, text := range []string{
		"asesora de ventas", "asesor comercial", "soy asesora", "trabajo como asesor", "asesora en un call center",
		"agente de viajes", "agente que me encargo de ventas", "asesor que me pagan por comisión",
		// Otras.
		"Asesor inmobiliario", "asesora financiera y contadora", "asesor jurídico externo", "era asesora", "soy una asesora independiente",
		"trabajaba de asesora en un banco", "agente de la policía", "Agente del INPEC", "analista de talento humano",
		"mi ocupación es asesor", "me desempeño como agente comercial", "asesor de seguros y ganadero", "asesora pedagógica",
		"agente educativa", "auxiliar de recurso humano", "soy docente y asesor", "asesora en ventas de ropa",
		"quiero decir que soy asesora", "ASESORA DE CRÉDITO.", "busco trabajo como asesora",
	} {
		if escalates(StateRegOccupation, text) {
			t.Errorf("%q es una ocupación", text)
		}
		if !escalates(StateRegAddress, text) {
			t.Errorf("%q: en los demás pasos, igual que siempre", text)
		}
	}
	if escalates(StateRegOccupation, "Hogar") {
		t.Error("«Hogar» no pide a nadie")
	}
}
