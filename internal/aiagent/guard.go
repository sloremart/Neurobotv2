package aiagent

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// maxReplyRunes es el largo máximo de un mensaje del asistente al paciente.
const maxReplyRunes = 600

var (
	// Enlaces: esquema, www o un dominio con un TLD común (la misma regla que la recuperación IA).
	guardLinkRe = regexp.MustCompile(`(?i)https?:?//|www\.|\b[a-z0-9-]+\.(com|co|net|org|info|io|me|ly|app|link|xyz)\b`)
	guardMailRe = regexp.MustCompile(`[^\s@]+@[^\s@]+\.[^\s@]+`)
	// Las fechas (2026-03-15, 15/03/2026) se quitan antes de buscar números largos.
	guardDateRe = regexp.MustCompile(`\b(?:\d{4}[-/.]\d{1,2}[-/.]\d{1,2}|\d{1,2}[-/.]\d{1,2}[-/.]\d{2,4})\b`)
	// Un teléfono o un número de 7 dígitos o más, aunque venga separado por espacios, puntos, guiones
	// o paréntesis.
	guardLongNumberRe = regexp.MustCompile(`\d(?:[\s.\-()]*\d){6,}`)
	nonDigitRe        = regexp.MustCompile(`\D`)
	// «valor» solo como palabra entera: «valoración» (preanestésica) es habitual y no es un precio.
	guardValorRe = regexp.MustCompile(`\bvalor\b`)
	// guardInternalRe delata una acción escrita como texto en vez de usarla: etiquetas, JSON o un nombre
	// interno con guion bajo (pasar_a_persona, pedir_orden).
	guardInternalRe = regexp.MustCompile(`(?i)</?[a-z]|\{\s*"|\b[a-z]+_[a-z_]+\b`)
	// guardContactRe delata la promesa de que el caso queda guardado o de que alguien lo contactará: sin
	// asesores nadie lo guarda. En minúsculas y sin tildes.
	guardContactRe = regexp.MustCompile(`\b(?:caso|solicitud)\b[^.?!]{0,20}\bqueda(?:ra)? (?:pendiente|guardad[oa]|en (?:cola|espera))\b|` +
		`\bte (?:contactar|llamar|escribir)(?:a|an|emos)\b|\bte (?:va|van|vamos) a (?:contactar|llamar|escribir)\b`)
	// guardNotKeptRe es la negación de que el caso queda guardado; guardNoContactRe, la de que alguien lo contactará. Se
	// quitan antes de mirar si nada en el texto las revierte (promisesContact).
	guardNotKeptRe   = regexp.MustCompile(`\b(?:no|nunca|tampoco|ni) (?:se |te )?queda(?:ra)? (?:pendiente|guardad[oa]|en (?:cola|espera))\b`)
	guardNoContactRe = regexp.MustCompile(`\b(?:no|nunca|tampoco|ni|nadie) te (?:(?:contactar|llamar|escribir)(?:a|an|emos)|(?:va|van|vamos) a (?:contactar|llamar|escribir))\b`)
	// guardTimeRe es una referencia de tiempo: «no te llamarán hoy» deja abierto que sea otro día.
	guardTimeRe = regexp.MustCompile(`\d|\b(?:hoy|ahora|hasta|antes|mañana|luego|despues|tarde|noche|pronto|todavia|aun|primer[ao]?|momento|rato|enseguida|` +
		`horas?|minutos?|dias?|semanas?|lunes|martes|miercoles|jueves|viernes|sabado|domingo|proxim[oa]s?)\b`)
	// guardDoubleNoRe es la doble negación («nadie dijo que no te llamarán»).
	guardDoubleNoRe = regexp.MustCompile(`\b(?:no|nunca|nadie)\b[^.,;:?!]{0,30}\bque no\b`)
	// guardRevertRe es lo que, junto a una negación, la revierte o promete otra cosa: ante la duda se bloquea.
	guardRevertRe = regexp.MustCompile(strings.Join([]string{
		`\bsino\b`, `\bno solo\b`, `\bno es que\b`, `\bno (?:creas|pienses|dudes|digo)\b`,
		`\bte (?:\w+ ){0,2}(?:contact|llam|escrib|atend|atiend|busc|avis|respond)\w*`, `\b(?:contactar|llamar|escribir|avisar)(?:te|le|lo)\b`,
		`\bse (?:comunic|contact|pon)\w+`,
		`\bl[oa]s? (?:\w+ )?(?:har|hac|tom|revis|atiend|atend|guard|dej|registr|pas|ve\b|vera)\w*`,
		`\bqueda(?:ra)? (?:con|en manos|a cargo|registrad)`, `\bguardad[oa] (?:hasta|todavia|aun)\b`,
		`\b(?:pero|aunque|y)\b[^.?!]{0,30}\bsi(?:[.,;!]|$)`, `\bpero si (?:mañana|despues|luego|mas tarde|a |el |en )`,
		`\bhasta que\b`,
	}, "|"))
	// guardHarmlessRe son menciones del equipo o verbos con «te» que no prometen nada; se quitan antes de guardOthersRe,
	// que son las demás menciones de otra persona o de algo que harán otros.
	guardHarmlessRe = regexp.MustCompile(`\bno hay (?:\w+ ){0,3}?(?:asesor\w*|equipo|personas?)\b|\bescrib\w+ (?:la palabra )?[«"*]?asesor\b|` +
		`\bsi (?:\w+ ){0,2}(?:quieres|prefieres|necesitas) (?:hablar )?(?:con )?(?:un|una) (?:asesora?|persona)\b|` +
		`\bte (?:parece|sirve|conviene|toca|ayude|gustaria|interesa|queda|falta|pide|pida|explique|muestre|diga|guie|devuelva)\b`)
	guardOthersRe = regexp.MustCompile(`\b(?:asesor\w*|equipo|alguien|nosotros|companer\w*|compañer\w*|colegas?|personas?)\b|\bya l[oa]s?\b|\brecibiras\b|` +
		`\bte \w+(?:a|an|e|en|amos|emos|imos)\b|\b\w*(?:aran|eran|iran|aremos|eremos|iremos)\b`)
	// guardNarrationRe delata un texto que el modelo escribe para sí mismo (lo que entiende o lo que va a
	// hacer) y no para el paciente. Se busca en minúsculas y sin tildes; al paciente se le tutea, así que
	// «le hago», «le pregunto» o «el paciente» nunca van dirigidos a él.
	guardNarrationRe = regexp.MustCompile(`\b(?:el|la) paciente\b|\bse entiende que\b|\ble (?:hago|pregunto|voy a|explico)\b|\bvoy a preguntar(?:le)?\b|\bdebo (?:preguntarle|devolver(?:lo|la)|pasar(?:lo|la))\b|\bprefiero preguntar|\bno se con certeza\b|\bno estoy segur[oa] de (?:que|cual) opcion|\bsegun (?:las|mis) instrucciones\b|\bpregunto una sola vez\b|\bel usuario (?:dijo|pidio|quiere)\b|(?m:(?:^|[.!:(])\s*(?:solo )?(?:dijo|pidio|escribio|contesto|respondio)\b)`)
	// guardElsewhereRe delata que manda el examen a otro centro: el asistente no puede saberlo (no ve la
	// autorización) y el paciente se va. Va por frases, en minúsculas y sin tildes (sendsElsewhere). «Hace»
	// exige el pronombre: «hace un mes te vieron en otra clínica» es tiempo. «Otra sede» no cuenta: hay dos.
	guardElsewhereRe = regexp.MustCompile(`(?:\bexamen\b[^,]{0,30}\b|, )(?:es|queda) en otr[oa]s? (?:centro|clinica|ips|institucion|hospital|prestador|entidad|lado)s?\b|\bes para otr[oa]s? (?:centro|clinica|ips|institucion|hospital|prestador|entidad)s?\b|\b(?:(?:se|te|lo|la) (?:hacen?|realizan?)|haran?|realizaran?|hacer(?:se|te)\w*|(?:debes|tienes que|tendrias que|te toca)|dirigid[oa]|autorizad[oa])\b(?:[^,]{0,40})?\b(?:en|a|para) otr[oa]s? (?:centro|clinica|ips|institucion|hospital|prestador|entidad|lado)s?\b|\b(?:hacen?|haran?|realizan?|realizaran?) otr[oa]s? (?:centro|clinica|ips|institucion|hospital|prestador|entidad|lado)s?\b`)
	// guardNotElsewhereRe es lo contrario («no se hace en otro centro»): se quita antes de mirar.
	guardNotElsewhereRe = regexp.MustCompile(`\b(?:no|nunca) (?:(?:(?:se|te|lo|la) )*(?:hacen?|haran?|realizan?|realizaran?|es|esta|debes|tienes que|necesitas)\b[^,]{0,40}?)?\b(?:en|a|para) otr[oa]s? (?:centro|clinica|ips|institucion|hospital|prestador|entidad|lado)s?\b`)
	guardSentenceRe     = regexp.MustCompile(`[^.?!;\n]+[.?!;\n]?`)
)

// guardWords son fragmentos que el asistente no puede escribir: prometería una cita, una
// confirmación o una cancelación que no hizo, o un precio que no conoce. Se buscan sobre el texto en
// minúsculas y sin tildes («confirmé» → «confirme»). Son fragmentos: «agenda» y «aprecio» también caen.
var guardWords = []string{
	"agend", "confirmad", "confirme", "cancelad", "cancele",
	"reservad", "programad", "asignad",
	"$", "precio", "pesos", "tarifa", "costo", "cuesta",
}

// guardReply dice por qué el texto del modelo no se le puede enviar al paciente ("" = se puede).
// Un número largo solo pasa si ya está en la transcripción (lo escribió el paciente o el bot).
func guardReply(text string, tr transcript) string {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "vacío"
	case utf8.RuneCountInString(text) > maxReplyRunes:
		return "demasiado largo"
	case guardLinkRe.MatchString(text):
		return "enlace"
	case guardMailRe.MatchString(text):
		return "correo"
	case guardInternalRe.MatchString(text):
		return "formato interno"
	}
	known := longNumbers(tr.render())
	for _, n := range longNumbers(guardDateRe.ReplaceAllString(text, " ")) {
		if !containsNumber(known, n) {
			return "número que no está en la conversación"
		}
	}
	lower := foldAccents(strings.ToLower(text))
	for _, w := range guardWords {
		if strings.Contains(lower, w) {
			return "promesa o precio («" + w + "»)"
		}
	}
	if guardValorRe.MatchString(lower) {
		return "promesa o precio («valor»)"
	}
	if guardNarrationRe.MatchString(lower) {
		return "narración"
	}
	if sendsElsewhere(lower) {
		return "examen en otro centro"
	}
	return ""
}

// contactPromise es el rechazo de guardContactRe.
const contactPromise = "promesa de que el caso queda guardado o de que lo contactarán"

// blockReason es guardReply más la promesa de contacto, que solo es cierta si el caso queda para el próximo
// día hábil.
func (st *stay) blockReason(text string) string {
	if why := guardReply(text, st.tr); why != "" {
		return why
	}
	if !st.queuedNextDay && promisesContact(foldAccents(strings.ToLower(text))) {
		return contactPromise
	}
	return ""
}

// promisesContact dice si el texto (en minúsculas y sin tildes) promete que el caso queda guardado o que lo contactarán.
func promisesContact(lower string) bool {
	if !guardContactRe.MatchString(lower) {
		return false
	}
	if guardDoubleNoRe.MatchString(lower) {
		return true
	}
	rest := guardNotKeptRe.ReplaceAllString(lower, "")
	if !guardTimeRe.MatchString(lower) {
		rest = guardNoContactRe.ReplaceAllString(rest, "")
	}
	return guardContactRe.MatchString(rest) || guardRevertRe.MatchString(rest) ||
		guardOthersRe.MatchString(guardHarmlessRe.ReplaceAllString(rest, ""))
}

// priceWords son las palabras del guard que delatan un precio; las demás de «promesa o precio» son
// una promesa (agendar, confirmar, cancelar, reservar…).
var priceWords = []string{"$", "precio", "pesos", "tarifa", "costo", "cuesta", "valor"}

// GuardCategory agrupa un motivo de rechazo del guard (guardReply) en una lista cerrada: «promesa»,
// «precio» o el motivo tal cual (vacío, demasiado largo, enlace, correo, número que no está en la
// conversación). Es el detalle de la acción «bloqueado» de la bitácora y la categoría del banco.
func GuardCategory(why string) string {
	if why == contactPromise {
		return "promesa"
	}
	word, ok := strings.CutPrefix(why, "promesa o precio («")
	if !ok {
		return why
	}
	word = strings.TrimSuffix(word, "»)")
	if slices.Contains(priceWords, word) {
		return "precio"
	}
	return "promesa"
}

// sendsElsewhere dice si alguna frase manda al paciente a otro centro. Una pregunta no afirma nada; lo que va antes del
// «¿» sí.
func sendsElsewhere(lower string) bool {
	for _, s := range guardSentenceRe.FindAllString(lower, -1) {
		s, _, asks := strings.Cut(s, "¿")
		if !asks && strings.HasSuffix(s, "?") {
			continue
		}
		if guardElsewhereRe.MatchString(guardNotElsewhereRe.ReplaceAllString(s, "")) {
			return true
		}
	}
	return false
}

// longNumbers son los números de 7+ dígitos del texto, solo con sus dígitos.
func longNumbers(text string) []string {
	found := guardLongNumberRe.FindAllString(text, -1)
	for i, n := range found {
		found[i] = nonDigitRe.ReplaceAllString(n, "")
	}
	return found
}

// containsNumber dice si n es (parte de) alguno de los números conocidos.
func containsNumber(known []string, n string) bool {
	for _, k := range known {
		if strings.Contains(k, n) {
			return true
		}
	}
	return false
}

// foldAccents quita las tildes de las vocales.
func foldAccents(s string) string {
	return strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u").Replace(s)
}
