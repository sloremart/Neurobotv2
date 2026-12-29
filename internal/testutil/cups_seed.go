// Package testutil reúne dobles y datos para las pruebas.
package testutil

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

var (
	seedRowRe    = regexp.MustCompile(`(?m)^\s*\('([^']+)', '((?:[^'\\]|\\.|'')*)', .*, ([01])\)[,;]?\s*$`)
	seedInsertRe = regexp.MustCompile(`(?s)INSERT INTO cups_procedimientos\b.*?;[ \t]*\r?(?:\n|$)`)
)

// CupsSeed lee el catálogo de CUPS que siembran las migraciones (migrationsDir, relativa al paquete de la prueba).
func CupsSeed(migrationsDir string) ([]domain.Procedure, error) {
	files, err := filepath.Glob(filepath.Join(migrationsDir, "*.up.sql"))
	if err != nil {
		return nil, err
	}
	var out []domain.Procedure
	unescape := strings.NewReplacer(`\n`, "\n", `\r`, "", `\t`, " ", `\'`, "'", `''`, "'", `\"`, `"`, `\\`, `\`)
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // archivo del repo, solo pruebas
		if err != nil {
			return nil, err
		}
		for _, insert := range seedInsertRe.FindAllString(string(raw), -1) {
			for _, m := range seedRowRe.FindAllStringSubmatch(insert, -1) {
				out = append(out, domain.Procedure{ID: len(out) + 1, Code: m[1], Name: unescape.Replace(m[2]), IsActive: m[3] == "1"})
			}
		}
	}
	return out, nil
}
