package handlers

import (
	"regexp"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// ctxCreatinineHelpShown: ya se le dijo qué hacer si no tiene el resultado. La segunda vez cuenta como un
// intento, para que quien sigue atascado llegue a una persona.
const ctxCreatinineHelpShown = "creatinine_help_shown"

// creatinineMissingText: sin el dato no se agenda (es la verificación de seguridad del contraste).
const creatinineMissingText = "Sin ese resultado no puedo agendar el examen con contraste: lo necesitamos para confirmar que es seguro para ti.\n\n" +
	"Pide a tu médico o a tu EPS el examen *Creatinina en sangre* (máximo 30 días). Cuando lo tengas, escríbenos de nuevo y agendamos tu cita.\n\n" +
	"Si ya lo tienes a la mano, escribe solo el número, ej: *0.96*. Si prefieres hablar con una persona, escribe *asesor*."

// creatinineSentence es un único número de creatinina rodeado solo de palabras que hablan de ella
// («Creatividad 0.83» es el corrector del teléfono). La lista es cerrada a propósito: con otra palabra, otro
// número, un signo u otra unidad no se sabe si el dato es ese, y se vuelve a preguntar.
var creatinineSentence = regexp.MustCompile(
	`^(?:(?:crea[a-z]*|serica|en|sangre|suero|mi|me|el|la|de|es|resultado|valor|examen|salio|dio)(?:[\s:=.]*[\s:=]))*` +
		`(\d{1,2}(?:[.,]\d{1,3})?)\s*(?:mg\s*/?\s*dl)?$`)

var (
	// creatinineNamed: la frase nombra la creatinina o su unidad; creatinineTold, solo que «es» o «dio» algo.
	creatinineNamed = regexp.MustCompile(`\bcrea|mg`)
	creatinineTold  = regexp.MustCompile(`\b(?:es|dio|salio)\b`)
	// notCreatinine: «el 28» es una fecha, y la creatinuria es de orina.
	notCreatinine = regexp.MustCompile(`\bel[\s:=.]*\d|creatinur`)
)

// letterOAsZero reconoce la letra O por un cero en un número con decimales, solo donde no puede ser la conjunción: sola
// delante del separador («O .97»), justo tras él («1.O5») o al final («0.9O»). «1O», «0.9o1» y «1o.9» no se adivinan.
var letterOAsZero = regexp.MustCompile(`(^|[\s:=])(\d{1,2}|o\s?)([.,])(o+\d*o*|\d+o*)(\s|mg|$)`)

// zerosForLetterO cambia esas O por ceros en un texto ya normalizado.
func zerosForLetterO(norm string) string {
	return letterOAsZero.ReplaceAllStringFunc(norm, func(s string) string {
		m := letterOAsZero.FindStringSubmatch(s)
		if m[2][0] == 'o' {
			m[2] = "0"
		}
		return m[1] + m[2] + m[3] + strings.ReplaceAll(m[4], "o", "0") + m[5]
	})
}

// creatinineFromText lee la creatinina de una frase corta; el número solo lo lee parseCreatinine. Si la frase
// no la nombra hace falta un decimal: «el examen es de 15» es un día. El número solo, con una O por cero, también vale.
func creatinineFromText(text string) (float64, bool) {
	written := normalizeOptionText(text)
	norm := zerosForLetterO(written)
	m := creatinineSentence.FindStringSubmatch(norm)
	if m == nil || notCreatinine.MatchString(norm) {
		return 0, false
	}
	onlyNumber := norm != written && norm == m[1]
	if !onlyNumber && !creatinineNamed.MatchString(norm) && (!creatinineTold.MatchString(norm) || !strings.ContainsAny(m[1], ".,")) {
		return 0, false
	}
	return parseCreatinine(m[1])
}

// noCreatinineText reconoce, ya normalizado, que el paciente no tiene el resultado. Exige la frase completa:
// «no entiendo» o «no tengo dudas» no lo dicen.
var noCreatinineText = regexp.MustCompile(
	`^(?:(?:aun |todavia )?no|no (?:aun|todavia)|no señora?|ningun[oa]` +
		`|(?:aun |todavia )?no (?:l[oa]s? )?(?:tengo|tenemos)` + creatinineObject +
		`|(?:aun |todavia )?no (?:me |se )?(?:l[oa]s? )?(?:he|ha|han|hemos) (?:hecho|tomado|realizado)` + creatinineObject +
		`|sin` + creatinineObject + `)$`)

const creatinineObject = `(?: (?:aun|todavia|ahora|ese|esa|esos|este|el|la|los|de|examen|examenes|resultado|resultados|creatinina|laboratorio|laboratorios|a la mano))*`

func saysNoCreatinine(text string) bool {
	return noCreatinineText.MatchString(normalizeOptionText(text))
}

// withoutCreatinineResult atiende a quien contesta que no tiene el resultado, y el botón de ese aviso. nil si
// el mensaje no es de eso, o si el aviso ya salió.
func withoutCreatinineResult(sess *session.Session, msg bird.InboundMessage) *sm.StateResult {
	switch {
	case msg.IsPostback && msg.PostbackPayload == "menu":
		return sm.NewResult(sm.StateCheckBusinessHours).
			WithClearCtx("__all__"). // como «menú»: ni la orden ni la recuperación IA de este paso siguen vivas
			WithEvent("creatinine_missing_menu", nil)
	case msg.IsPostback || sess.GetContext(ctxCreatinineHelpShown) != "" || !saysNoCreatinine(msg.Text):
		return nil
	}
	return sm.NewResult(sess.CurrentState).
		WithContext(ctxCreatinineHelpShown, "1").
		WithButtons(creatinineMissingText, sm.Button{Text: "Volver al menú", Payload: "menu"}).
		WithEvent("creatinine_missing", nil)
}
