package services

import (
	"fmt"
	"slices"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// PrepItem es un estudio de la cita con su fila del catálogo.
type PrepItem struct {
	Name      string
	Procedure *domain.Procedure
}

// PrepGroup es una preparación, con su video y su audio, y los estudios a los que aplica.
type PrepGroup struct {
	Names       []string
	Preparation string
	VideoURL    string
	AudioURL    string
}

// GroupPreparations junta los estudios que tienen la misma preparación, en el orden en que aparecen: varias
// resonancias comparten un texto de 1.500 caracteres, y repetirlo pasaba el tope de WhatsApp. Solo se ignoran
// los espacios: con cualquier otra diferencia, también de video o audio, son preparaciones distintas.
func GroupPreparations(items []PrepItem) []PrepGroup {
	var groups []PrepGroup
	type prepKey struct{ text, video, audio string }
	byKey := make(map[prepKey]int)
	for _, it := range items {
		p := it.Procedure
		key := prepKey{strings.Join(strings.Fields(p.Preparation), " "), p.VideoURL, p.AudioURL}
		i, seen := byKey[key]
		if !seen {
			i = len(groups)
			byKey[key] = i
			groups = append(groups, PrepGroup{Preparation: strings.TrimSpace(p.Preparation), VideoURL: p.VideoURL, AudioURL: p.AudioURL})
		}
		if it.Name != "" && !slices.Contains(groups[i].Names, it.Name) {
			groups[i].Names = append(groups[i].Names, it.Name)
		}
	}
	return groups
}

// RenderPreparations escribe una línea por preparación («- Para *A* y *B*: …»), con su video y su
// audio debajo. Los estudios sin preparación no salen. bullet es la viñeta y videoLabel, el rótulo del video.
func RenderPreparations(items []PrepItem, bullet, videoLabel string) string {
	var b strings.Builder
	for _, g := range GroupPreparations(items) {
		if g.Preparation == "" {
			continue
		}
		fmt.Fprintf(&b, "\n%s Para %s: %s", bullet, boldNames(g.Names), g.Preparation)
		if g.VideoURL != "" {
			fmt.Fprintf(&b, "\n  📹 %s: %s", videoLabel, g.VideoURL)
		}
		if g.AudioURL != "" {
			fmt.Fprintf(&b, "\n  🎵 Audio: %s", g.AudioURL)
		}
	}
	return b.String()
}

// boldNames escribe los nombres en negrita como una enumeración: «*A*, *B* y *C*».
func boldNames(names []string) string {
	if len(names) == 0 {
		return "*tu examen*"
	}
	bold := make([]string, len(names))
	for i, n := range names {
		bold[i] = "*" + n + "*"
	}
	return JoinNames(bold)
}

// JoinNames une los nombres como una enumeración: «A, B y C».
func JoinNames(names []string) string {
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " y " + names[last]
}
