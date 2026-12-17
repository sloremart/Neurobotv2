// Package pricing guarda la tabla de precios de los modelos del asistente virtual con IA. La usan el
// banco de medición y la API interna que calcula el costo por conversación.
package pricing

import "github.com/neuro-bot/neuro-bot/internal/llm"

// Price son los precios de un modelo en USD por millón de tokens: entrada sin caché, salida,
// escritura en la caché de 5 minutos y lectura de la caché.
type Price struct {
	Input, Output, CacheWrite, CacheRead float64
	// Note es una salvedad que el informe muestra junto a los precios.
	Note string
}

// prices sale de la guía de la API de Claude (shared/models.md y shared/model-migration.md;
// la escritura de 5 min es 1,25x la entrada según shared/prompt-caching.md). SON los de la guía al
// 2026-12-15: revisar los vigentes de Anthropic antes de citar un costo. Un modelo que no está aquí
// no tiene costo en el informe (solo tokens).
var prices = map[string]Price{
	// Haiku 5.5: lectura 0,1x y escritura 1,25x de la entrada (model-migration.md, Migrating to Claude
	// Haiku 5.5).
	"claude-haiku-5-5": {
		Input: 0.10, Output: 0.50, CacheWrite: 0.125, CacheRead: 0.01,
		Note: "precios para prompts de hasta 100K tokens; por encima la guía da 0.50 / 2.50 (no se modela)",
	},
	// Sonnet 5.5: escritura de 5 min 2,50 y lectura 0,10 (model-migration.md, Migrating to Claude Sonnet 5.5).
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheWrite: 2.5, CacheRead: 0.10},
	// Opus 5.5: lectura 0,20 (models.md); escritura 1,25x de 4 (prompt-caching.md).
	"claude-opus-5-5": {Input: 4, Output: 20, CacheWrite: 5, CacheRead: 0.20},
}

// Lookup devuelve el precio del modelo; false si no está en la tabla.
func Lookup(model string) (Price, bool) {
	p, ok := prices[model]
	return p, ok
}

// Cost es el costo en USD del uso con los precios del modelo; false si el modelo no tiene precio
// (no se inventa).
func Cost(model string, u llm.Usage) (float64, bool) {
	p, ok := Lookup(model)
	if !ok {
		return 0, false
	}
	return float64(u.InputTokens)/1e6*p.Input + float64(u.OutputTokens)/1e6*p.Output +
		float64(u.CacheWriteTokens)/1e6*p.CacheWrite + float64(u.CacheReadTokens)/1e6*p.CacheRead, true
}
