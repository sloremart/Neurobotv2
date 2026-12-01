package worker

import (
	"fmt"

	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// chatEventMirror dice cómo copiar un evento del chat a la traza de la sesión (flow_events).
type chatEventMirror struct {
	flow, step string
	// reasonKey es el dato del evento que va como reason ("" = sin reason); fixedReason se usa si no.
	reasonKey   string
	fixedReason string
	// attrs mapea un dato del evento a una clave de attrs permitida (observability.allowedAttrKeys).
	attrs map[string]string
}

// chatEventTrace son los eventos del chat de los flujos que no emiten traza propia (resultados,
// imágenes, SIAU, medicamentos, menú y menú posterior): sin esta copia no salían en /flow-trace ni
// /flow-stats (observabilidad de la salida a producción, 2026-11-30). Solo datos sin PII: nunca el
// tipo de estudio, el medicamento ni el documento.
var chatEventTrace = map[string]chatEventMirror{
	// Resultados de estudios (flujo verificado y enlace de siempre).
	"results_menu":                {flow: "resultados", step: "inicio"},
	"results_verification_failed": {flow: "resultados", step: "verificacion_fallida", attrs: map[string]string{"attempt": "n"}},
	"results_verified":            {flow: "resultados", step: "verificado"},
	"results_sent":                {flow: "resultados", step: "pdf_enviado"},
	"results_fallback_link":       {flow: "resultados", step: "enlace_portal", reasonKey: "reason"},
	"results_none":                {flow: "resultados", step: "sin_resultados"},
	"results_name_mismatch":       {flow: "resultados", step: "sin_resultados", fixedReason: "name_mismatch"},
	"results_restarted":           {flow: "resultados", step: "reiniciado", reasonKey: "reason"},
	"results_shown":               {flow: "resultados", step: "enlace_resultados"},
	"ooh_results_shown":           {flow: "resultados", step: "enlace_resultados", fixedReason: "ooh"},
	// Imágenes (Lumier) y SIAU.
	"imaging_link_sent": {flow: "imagenes", step: "enlace_enviado", reasonKey: "source"},
	"siau_requested":    {flow: "siau", step: "solicitado"},
	// Menú principal, fuera de horario y menú posterior.
	"menu_selected":           {flow: "menu", step: "opcion", reasonKey: "option"},
	"out_of_hours_menu_shown": {flow: "menu", step: "fuera_de_horario"},
	"locations_shown":         {flow: "menu", step: "ubicacion"},
	"ooh_locations_shown":     {flow: "menu", step: "ubicacion", fixedReason: "ooh"},
	"help_shown":              {flow: "menu", step: "ayuda"},
	"post_action_selected":    {flow: "menu", step: "accion_posterior", reasonKey: "action"},
	"fallback_restart":        {flow: "menu", step: "volver_al_inicio"},
	"fallback_end":            {flow: "menu", step: "terminar_chat"},
	"farewell_sent":           {flow: "menu", step: "despedida"},
	// Aplicación de medicamentos.
	"medication_not_sanitas":                {flow: "medicamentos", step: "entidad_no_habilitada", attrs: map[string]string{"contract": "contrato"}},
	"medication_sanitas_confirmed":          {flow: "medicamentos", step: "entidad_ok"},
	"medication_excel_found":                {flow: "medicamentos", step: "en_listado"},
	"medication_not_in_list":                {flow: "medicamentos", step: "no_en_listado"},
	"medication_sin_autorizacion":           {flow: "medicamentos", step: "sin_autorizacion"},
	"medication_ocr_failed":                 {flow: "medicamentos", step: "orden_ilegible", fixedReason: "ocr_failed"},
	"medication_ocr_no_name":                {flow: "medicamentos", step: "orden_ilegible", fixedReason: "no_name"},
	"medication_order_validated":            {flow: "medicamentos", step: "orden_validada"},
	"medication_order_mismatch":             {flow: "medicamentos", step: "orden_no_coincide"},
	"medication_order_confirmed_by_patient": {flow: "medicamentos", step: "orden_confirmada_paciente"},
	"medication_order_retry":                {flow: "medicamentos", step: "orden_reintento"},
	"medication_symptoms_present":           {flow: "medicamentos", step: "sintomas"},
	"medication_endovenosa_escalated":       {flow: "medicamentos", step: "endovenosa_escalada"},
	"medication_prepare_schedule":           {flow: "medicamentos", step: "agendar"},
}

// traceChatEvents copia a la traza de la sesión los eventos del turno que están en chatEventTrace.
func traceChatEvents(sessionID, phone string, events []statemachine.Event) {
	for _, ev := range events {
		m, ok := chatEventTrace[ev.Type]
		if !ok {
			continue
		}
		opts := observability.EmitOpts{Phone: phone, Reason: m.fixedReason}
		if m.reasonKey != "" {
			if v, ok := ev.Data[m.reasonKey]; ok && v != nil {
				opts.Reason = fmt.Sprint(v)
			}
		}
		for from, to := range m.attrs {
			if v, ok := ev.Data[from]; ok {
				if opts.Attrs == nil {
					opts.Attrs = map[string]interface{}{}
				}
				opts.Attrs[to] = v
			}
		}
		observability.Emit(observability.TraceSession(sessionID), m.flow, m.step, opts)
	}
}
