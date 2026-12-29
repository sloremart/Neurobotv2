package statemachine

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// La pregunta de ocupación del registro se contesta a veces con las palabras que piden una persona («asesora de
// ventas»). Ante la duda es un pedido: solo es la respuesta con una marca clara y sin un verbo que pida a alguien.

var (
	// occupationPersonRe son las palabras que se examinan; «persona» solo la mira el asistente.
	occupationPersonRe = regexp.MustCompile(`^(?:agentes?|asesor(?:a|es)?|humano|personas?)$`)
	// occupationRequestRe son los verbos que piden a alguien, delante de la palabra.
	occupationRequestRe = regexp.MustCompile(`^(?:[qk]u?iero|quero|ocupo|busco|buscamos|colabor\w+|quisiera|queremos|queria|ne[cs]e[cs]it\w*|requiero|deseo|deseamos|prefiero|solicit\w+|exijo|urge|` +
		`pued[eao]\w*|podri\w+|habl(?:ar|o|e|emos)|chatear|hay|dame|deme|denme|regal\w+|atiend[ae]n?|atiendan?me|ayud(?:a|e|en|ar|ame|eme|enme|arme)|` +
		`esper(?:o|ar|ando)|pas(?:a|e|en|ar)(?:me)?|ponga(?:n)?me|comuni(?:co|ca|cas|can|car|que|quen)(?:me)?|contact(?:o|a|e|en|ar)(?:me)?|` +
		`llam(?:a|e|en|ar)(?:me)?|transfier\w+|transferir\w*|remit[ae]\w*|mand[ae]n?me|envi[ae]n?me|comuniqu\w+|conect[ae]\w*)$`)
	// occupationIdentityRe dice que se habla de uno mismo («necesito decir que soy asesora»).
	occupationIdentityRe = regexp.MustCompile(`^(?:soy|era|fui|ser|como|trabaj\w+|labor\w*|ocupacion|profesion|oficio|cargo)$`)
	// occupationBeforeRe y occupationAfterRe son las marcas, pegadas a la palabra por delante y por detrás.
	occupationBeforeRe = regexp.MustCompile(`(?:^| )(?:(?:soy|era|fui|ser|como|(?:trabaj|labor)\w+ (?:como|de)|(?:ocupacion|profesion|oficio|cargo)(?: es| de)?)` +
		`(?: (?:un|una|la|el|muy|buen|buena|gran|ex))*|soy (?:\w+ ){1,3}y)$`)
	occupationAfterRe = regexp.MustCompile(`^(?:que (?:me (?:encargo|pagan|dedico|desempeno)|trabaj\w+|vendo|gano|atiendo)\b|por comision\b|` +
		`(?:(?:comercial|empresarial|profesional|laboral|legal|integral|pensional|previsional|ambiental|espiritual|cultural|penitenciari[oa]|policial|judicial)(?:es)?|` +
		`(?:inmobiliari|financier|juridic|extern|tributari|bancari|educativ|pedagogic|academic|tecnic|aduaner|agropecuari|comunitari|politic|publicitari|logistic|turistic|viajer)[oa]s?|` +
		`(?:contable|independiente|agricola|publicista|junior|senior)s?|ventas|seguros|viajes|transito|creditos?|call|freelance|bilingue)\b)`)
	// occupationHelpRe es el pedido que va detrás: «un asesor comercial que me ayude».
	occupationHelpRe = regexp.MustCompile(`\bque (?:me |nos )?(?:ayud|atiend|llame|contacte|colabor|expli|orient|escrib|respond|resuelv)|\b(?:por ?favor|porfa\w*|porfis|urgente)\b`)
	// occupationPeopleRe es el cuidado o la atención de personas como oficio.
	occupationPeopleRe = regexp.MustCompile(`\bcuid\w+(?: \w+){0,2}$`)
)

// notOccupationObjects son los complementos de «asesor de/en …» que hablan de la clínica o de la atención, no de un oficio.
var notOccupationObjects = []string{
	"ustedes", "verdad", "carne", "inmediato", "una", "uno", "turno", "citas", "cita", "agendamiento", "resultados", "neuro", "neurodx",
	"aqui", "aca", "nuevo", "urgencia", "siau", "resonancia", "resonancias", "clinica", "entidad", "eps", "ips", "sede", "linea", "pagina",
	"chat", "bot", "centro", "whatsapp", "vivo", "persona", "este", "esta", "ese", "momento", "caso", "mi", "lo", "que", "espera", "general",
	"ahora", "guardia", "planta", "servicio", "hospital", "medicamentos", "espanol",
}

// AsksForAgent es IsEscalationKeyword en un paso: en la pregunta de ocupación, «asesora de ventas» es la respuesta.
func AsksForAgent(step, text string) bool { return requestedAgentWord(step, text) != "" }

// requestedAgentWord es escalationKeyword con la regla de AsksForAgent.
func requestedAgentWord(step, text string) string {
	if step == StateRegOccupation && IsOccupationAnswer(text) {
		return ""
	}
	return escalationKeyword(text)
}

// IsOccupationAnswer dice si las palabras que piden una persona son, en este texto, parte de una ocupación. false si no
// hay ninguna, si alguna no lleva una marca clara o si un verbo la pide.
func IsOccupationAnswer(text string) bool {
	words := strings.FieldsFunc(NormalizeButtonTitle(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i := range words {
		words[i] = strings.ReplaceAll(words[i], "ñ", "n")
	}
	found := false
	for i, w := range words {
		if !occupationPersonRe.MatchString(w) {
			continue
		}
		if requestsPerson(words, i) || !marksOccupation(words, i) {
			return false
		}
		found = true
	}
	return found
}

// requestsPerson dice si un verbo o una fórmula pide a la persona de words[i].
func requestsPerson(words []string, i int) bool {
	for j := i - 1; j >= 0 && !occupationIdentityRe.MatchString(words[j]); j-- {
		if occupationRequestRe.MatchString(words[j]) {
			return true
		}
	}
	if occupationHelpRe.MatchString(strings.Join(words[i+1:], " ")) {
		return true
	}
	// «Un asesor de ventas», «con el asesor comercial»: la ocupación propia se escribe sin artículo, salvo «soy un…».
	return i > 0 && slices.Contains([]string{"un", "una", "el", "la", "algun", "alguna", "con", "al"}, words[i-1]) &&
		!strings.HasPrefix(words[i], "persona") && !occupationBeforeRe.MatchString(strings.Join(words[:i], " "))
}

// marksOccupation dice si words[i] lleva una marca clara de oficio.
func marksOccupation(words []string, i int) bool {
	before, after := strings.Join(words[:i], " "), words[i+1:]
	switch words[i] {
	case "humano":
		return i > 0 && slices.Contains([]string{"talento", "recurso", "capital", "desarrollo"}, words[i-1])
	case "personas":
		return true
	case "persona":
		return occupationPeopleRe.MatchString(before)
	}
	if occupationBeforeRe.MatchString(before) || occupationAfterRe.MatchString(strings.Join(after, " ")) {
		return true
	}
	if len(after) < 2 || !slices.Contains([]string{"de", "del", "en"}, after[0]) {
		return false
	}
	object := after[1:]
	if len(object) > 1 && slices.Contains([]string{"la", "el", "las", "los", "un"}, object[0]) {
		object = object[1:]
	}
	return !slices.Contains(notOccupationObjects, object[0])
}
