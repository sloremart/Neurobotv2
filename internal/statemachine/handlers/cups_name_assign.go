package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// ASIGNACIÓN DEL CÓDIGO POR NOMBRE EN VALIDATE_OCR (decisión del dueño, 2026-11-03). El OCR ya no elige
// un código de la lista del catálogo: si la orden no lo trae, devuelve el nombre tal cual y aquí se
// resuelve (reglas en services/cups_name.go). Va al INICIO de VALIDATE_OCR porque es el embudo de toda
// orden leída (foto, orden guardada, página añadida, orden de EMG): así un CUPS sin código nunca llega a
// la cobertura, y lo asignado pasa por la misma validación del catálogo que un código leído. Lo que no se
// asigna con seguridad va al agente con el motivo de siempre de la orden sin código (ocr_sin_codigo).

// firstVisitSubjects son los asuntos de SIESA de las consultas de primera vez (fisiatría, neurología y
// neuropediatría): lo único que se le ofrece a una interconsulta que no dice control.
var firstVisitSubjects = map[int]bool{1: true, 8: true, 10: true}

// assignByName resuelve el código de un procedimiento leído sin código.
func (r *cupsResolver) assignByName(ctx context.Context, cup services.CUPSEntry) services.CupsNameResolution {
	catalog := r.activeCatalog(ctx)
	if cup.IsInterconsulta && services.ReadsAssessmentAndFollowUp(cup.Name) {
		return assessmentDoubt(cup.Name, r.firstVisitCatalog(ctx), catalog)
	}
	// Una interconsulta es una primera vez, salvo que la orden diga control o seguimiento.
	firstVisit := cup.IsInterconsulta && !services.ReadsFollowUp(cup.Name)
	if firstVisit {
		catalog = r.firstVisitCatalog(ctx)
	}
	candidates := cupsCandidates(catalog)
	var choose func(string, []services.CupsCandidate) string
	if r.reader != nil {
		choose = func(read string, shortlist []services.CupsCandidate) string {
			// Sin llamadas extra que gastar en la orden, el procedimiento queda en duda con sus candidatos.
			if r.modelCapReached() {
				return ""
			}
			mctx, cancel, ok := modelContext(ctx)
			if !ok {
				slog.Warn("asignación por nombre omitida: no queda presupuesto en el mensaje")
				return ""
			}
			defer cancel()
			r.modelCalls++
			code, err := r.reader.ChooseCupsByName(mctx, read, shortlist)
			if err != nil {
				slog.Warn("asignación por nombre: el modelo falló", "error", err)
				return ""
			}
			return code
		}
	}
	res := services.ResolveCupsByName(cup.Name, candidates, firstVisit, choose)
	// Un código que ya está en la orden dejaría el procedimiento duplicado: es duda.
	if res.Code != "" {
		code := utils.BaseCupCode(res.Code)
		if r.inOrder[code] {
			res.Code, res.Name, res.Via = "", "", ""
		} else {
			r.inOrder[code] = true
		}
	}
	return res
}

func cupsCandidates(catalog []domain.Procedure) []services.CupsCandidate {
	out := make([]services.CupsCandidate, 0, len(catalog))
	for _, p := range catalog {
		out = append(out, services.CupsCandidate{Code: p.Code, Name: p.Name})
	}
	return out
}

// assessmentDoubt es la interconsulta de «valoración y seguimiento»: suele ser una primera remisión, así que el
// asesor decide entre la primera vez y el control.
func assessmentDoubt(name string, firstVisits, catalog []domain.Procedure) services.CupsNameResolution {
	name = strings.ReplaceAll(services.FoldText(name), "VALORAR", "VALORACION")
	first := services.ResolveCupsByName(name, cupsCandidates(firstVisits), true, nil).Candidates
	control := services.ResolveCupsByName(name, cupsCandidates(catalog), false, nil).Candidates
	var out []services.CupsCandidate
	for i := range max(len(first), len(control)) { // alternados: los mejores de cada uno caben en la nota
		for _, list := range [][]services.CupsCandidate{first, control} {
			if i < len(list) && !slices.Contains(out, list[i]) {
				out = append(out, list[i])
			}
		}
	}
	return services.CupsNameResolution{Candidates: out[:min(len(out), maxCupsCandidates)]}
}

// firstVisitCatalog son las consultas de primera vez del catálogo activo: las consultas por nombre y,
// de ellas, las de un asunto de primera vez (el asunto se pregunta solo para esas pocas).
func (r *cupsResolver) firstVisitCatalog(ctx context.Context) []domain.Procedure {
	if r.firstVisits != nil {
		return r.firstVisits
	}
	r.firstVisits = []domain.Procedure{}
	for _, p := range r.activeCatalog(ctx) {
		if !strings.Contains(strings.ToUpper(p.Name), "CONSULTA") {
			continue
		}
		subject, err := r.repo.FindSubjectTypeForCups(ctx, p.Code)
		if err != nil {
			// Sin el asunto esa consulta no se ofrece y la interconsulta puede quedar en duda: que se vea.
			slog.Warn("asignación por nombre: no se pudo leer el asunto de una consulta", "cups_code", p.Code, "error", err)
			continue
		}
		if firstVisitSubjects[subject] {
			r.firstVisits = append(r.firstVisits, p)
		}
	}
	return r.firstVisits
}

// cupsNameDoubtNote es la nota del agente para un procedimiento sin código que no se asignó: el nombre
// leído y los candidatos del catálogo. Sin datos del paciente.
func cupsNameDoubtNote(name string, candidates []services.CupsCandidate) string {
	if len(candidates) == 0 {
		return fmt.Sprintf("PROCEDIMIENTO SIN CÓDIGO: la orden dice «%s» y el catálogo no trae ninguno parecido. "+
			"Verifica la orden y devuelve los CUPS correctos.", oneLine(name))
	}
	parts := make([]string, 0, len(candidates))
	for _, c := range candidates {
		parts = append(parts, fmt.Sprintf("%s «%s»", c.Code, c.Name))
	}
	return fmt.Sprintf("PROCEDIMIENTO SIN CÓDIGO: la orden dice «%s» y no se le pudo asignar un código con seguridad. "+
		"Candidatos del catálogo: %s. Verifica la orden y devuelve los CUPS correctos.", oneLine(name), strings.Join(parts, "; "))
}

// cupsReadDoubtNote es la nota del agente para dos lecturas de la misma orden que se parecen solo por
// prefijo (services.CUPSEntry.ReadDoubtWith): pueden ser el mismo procedimiento u otro.
func cupsReadDoubtNote(name, other string) string {
	return fmt.Sprintf("POSIBLE MALA LECTURA DEL CUPS: la orden dice «%s» sin código y en otra hoja «%s». Pueden ser "+
		"el mismo procedimiento o dos distintos (unilateral o bilateral, otra cantidad, sedación u observaciones). "+
		"Verifica la orden y devuelve los CUPS correctos.",
		oneLine(name), oneLine(other))
}

// cupsConflictNote es la nota del agente para un CUPS con código cuyo nombre leído contradice el del
// catálogo (guarda de VALIDATE_OCR).
func cupsConflictNote(cup services.CUPSEntry, catalogName string) string {
	return fmt.Sprintf("POSIBLE MALA LECTURA DEL CUPS: el OCR leyó %s «%s», pero en el catálogo %s es «%s» y los "+
		"nombres se contradicen. Verifica la orden y devuelve los CUPS correctos.",
		cup.Code, oneLine(cup.Name), cup.Code, catalogName)
}

// cupsContrastUnclearNote es la nota del agente para un CUPS con código cuyo nombre leído menciona el
// contraste de una forma que no se entiende (services.ContrastUnclear).
func cupsContrastUnclearNote(cup services.CUPSEntry, catalogName string) string {
	return fmt.Sprintf("POSIBLE MALA LECTURA DEL CUPS: el OCR leyó %s «%s» y no se entiende si es con o sin contraste; "+
		"en el catálogo %s es «%s». Verifica la orden y devuelve los CUPS correctos.",
		cup.Code, oneLine(cup.Name), cup.Code, catalogName)
}

// cupsAssignmentsLine es la línea del resumen del agente con los códigos asignados por nombre.
func cupsAssignmentsLine(sess *session.Session) string {
	var list []cupsCorrection
	if err := json.Unmarshal([]byte(sess.GetContext(ctxCupsNameAssignments)), &list); err != nil {
		return ""
	}
	parts := make([]string, 0, len(list))
	for _, c := range list {
		via := "elegido por el modelo"
		if c.Via == services.CupsNameViaEqual {
			via = "nombre igual en el catálogo"
		}
		parts = append(parts, oneLine(fmt.Sprintf("%s ← «%s» (%s)", c.Used, c.Name, via)))
	}
	return strings.Join(parts, "; ")
}
