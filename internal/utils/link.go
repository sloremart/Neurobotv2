package utils

import "regexp"

var (
	// linkRe es más estricta que la de los filtros de la IA: la gente escribe sin espacio tras el punto
	// («gracias.me ayudas»), así que un dominio sin https ni www solo cuenta si trae una ruta.
	linkRe       = regexp.MustCompile(`(?i)https?:?//|\bwww\.[a-z0-9]`)
	linkDomainRe = regexp.MustCompile(`(?i)\b[a-z0-9-]+\.(?:com|co|net|org|info|io|me|ly|app|link|xyz|gl|ms|be|page)/[^\s/]`)
	linkMailRe   = regexp.MustCompile(`[^\s@]*\s*@[^\s@]+`)
)

// ContainsLink dice si el texto que escribió un paciente trae un enlace. Un correo no lo es.
func ContainsLink(text string) bool {
	return linkRe.MatchString(text) || linkDomainRe.MatchString(linkMailRe.ReplaceAllString(text, " "))
}
