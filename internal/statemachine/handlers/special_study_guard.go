package handlers

import (
	"context"
	"fmt"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Textos al paciente cuando un estudio especial (EEG, sueño, video) va al asesor.
const (
	specialStudyContextText    = "Los *estudios del sueño* requieren una coordinación especial."
	specialStudyPromiseText    = "Te comunicaremos con un agente para programar tu cita."
	specialStudyRescheduleText = "Para cambiar la cita de este estudio te comunicamos con un asesor."
	// Quien llega de la lista de espera no tiene una cita que cambiar.
	specialStudyWaitingListText = "Para agendar este estudio te comunicamos con un asesor."
)

// Notas al asesor de las escalaciones de un especial fuera de CHECK_SPECIAL_CUPS.
const (
	specialRescheduleNote    = "Reprogramación de estudio especial"
	specialWaitingListNote   = "Lista de espera de estudio especial"
	specialRescheduleCommand = "Reprogramacion de estudio especial"
)

// blockedSpecialResult es la guarda única de los estudios especiales: si el grupo actual trae un
// especial que el bot no agenda (services.SpecialStudyBookable: todo lo que no sea un EEG, un estudio de sueño
// o un video de 4, 6, 12 o 24 horas, con su fila base activa y con la casilla agenda_bot), devuelve la escalación al asesor
// con motivo estudio_sueno; si no, nil. Corre en CHECK_SPECIAL_CUPS, a la entrada de SEARCH_SLOTS (reprogramaciones y lista de espera entran ahí
// directo) y antes de grabar en CREATE_APPOINTMENT, así que apagar la casilla corta cualquier camino.
// reschedule elige el texto y la nota de un cambio de cita: el de reprogramar, o el de agendar si viene
// de la lista de espera (no hay cita que cambiar).
func blockedSpecialResult(ctx context.Context, sess *session.Session, procRepo repository.ProcedureRepository, source string, reschedule bool) *sm.StateResult {
	code, blocked := blockedSpecialInGroup(ctx, sess, procRepo)
	if !blocked {
		return nil
	}
	return specialStudyEscalation(sess, code, source, reschedule)
}

// specialStudyEscalation arma la escalación al asesor de un estudio especial, con motivo estudio_sueno.
func specialStudyEscalation(sess *session.Session, code, source string, reschedule bool) *sm.StateResult {
	flow := "agendar"
	if reschedule {
		flow = "reprogramar"
		if sess.GetContext("reschedule_appt_id") == "" {
			flow = "lista_espera"
		}
	}
	// Mismas claves que antes de la guarda: «cups» en la traza y «cups_code» en chat_events.
	observability.Emit(observability.TraceSession(sess.ID), "agendar", "special_escalated",
		observability.EmitOpts{
			Phone: sess.PhoneNumber, Reason: "sleep_study",
			Attrs: map[string]interface{}{"cups": code, "source": source, "flow": flow},
		})

	r := sm.NewResult(sm.StateEscalateToAgent).
		WithContext(sm.CtxEscalationReason, sm.EscalationReasonSleepStudy).
		WithEvent("special_cups_sleep_study", map[string]interface{}{"cups_code": code, "source": source, "flow": flow})
	if !reschedule {
		return r.WithEscalationText(specialStudyContextText, specialStudyPromiseText)
	}
	text := specialStudyRescheduleText
	if flow == "lista_espera" {
		text = specialStudyWaitingListText
	}
	return r.WithEscalationText("", text).
		WithContext("escalation_note", specialRescheduleNoteFor(sess, code))
}

// blockedSpecialInGroup devuelve el primer especial del grupo actual que el bot no puede agendar.
// Sin catálogo falla cerrado: todo especial va al asesor. Uno con sedación (de la orden o del
// paciente) tampoco: su agenda sería la de SOPORTE SEDACIÓN (asunto 17), que el bot no usa para él.
func blockedSpecialInGroup(ctx context.Context, sess *session.Session, procRepo repository.ProcedureRepository) (string, bool) {
	codes := []string{sess.GetContext("cups_code")}
	for _, c := range currentGroupCups(sess, sess.GetContext("cups_code")) {
		codes = append(codes, c.Code)
	}
	if sess.GetContext("is_sedated") == "1" || sess.GetContext("ocr_is_sedated") == "1" {
		for _, c := range codes {
			if services.IsSpecialStudy(c) {
				return c, true
			}
		}
	}
	if procRepo == nil {
		for _, c := range codes {
			if services.IsSpecialStudy(c) {
				return c, true
			}
		}
		return "", false
	}
	return services.SpecialStudyBlocked(ctx, procRepo, codes)
}

// specialRescheduleNoteFor es la nota al asesor (va en el resumen de Bird y de Néctar): qué estudio
// y, si es una reprogramación, qué cita.
func specialRescheduleNoteFor(sess *session.Session, code string) string {
	rid := sess.GetContext("reschedule_appt_id")
	if rid == "" {
		return fmt.Sprintf("%s: CUPS %s", specialWaitingListNote, code)
	}
	note := fmt.Sprintf("%s: CUPS %s, cita %s", specialRescheduleNote, code, rid)
	if date, hour, _, ok := rescheduledAppointmentFacts(sess); ok {
		note += strings.TrimRight(fmt.Sprintf(" del %s %s", date, hour), " ")
	}
	return note
}

// specialRescheduleCommands son la situación y las acciones de la nota de comandos de Bird cuando
// la escalación es la de un especial desde la búsqueda o la grabación (ok=false si no lo es).
func specialRescheduleCommands(sess *session.Session, cupsCode, cupsName, patientName, patientDoc string) (situation, actions string, ok bool) {
	if sess.GetContext(sm.CtxEscalationReason) != sm.EscalationReasonSleepStudy {
		return "", "", false
	}
	kind := "Estudio especial (el bot no lo agenda)"
	if rid := sess.GetContext("reschedule_appt_id"); rid != "" {
		kind = fmt.Sprintf("%s — cita %s", specialRescheduleCommand, rid)
	} else if sess.GetContext("from_waiting_list") == "1" {
		kind = "Lista de espera de estudio especial"
	}
	situation = fmt.Sprintf("%s.\nProcedimiento: %s (%s)\nPaciente: %s | Doc: %s", kind, cupsName, cupsCode, patientName, patientDoc)
	actions = "- Coordina la cita manualmente y luego:\n" +
		"  /bot cerrar — Cerrar cuando termines"
	return situation, actions, true
}

// sleepReadConflict dice si lo leído contradice el código de un estudio de sueño. El nombre del catálogo (al
// revalidar, o asignado por nombre igual) no se compara, pero en la polisomnografía las observaciones sí.
func sleepReadConflict(cup services.CUPSEntry, code, catalogName string) bool {
	if cup.Name == catalogName {
		return !services.IsCPAP(code) && services.SleepNameConflict(code, cup.Observations, "")
	}
	return services.SleepNameConflict(code, cup.Name, cup.Observations)
}

// sleepConflictNote es la nota al asesor de esa contradicción: lo leído y los dos estudios posibles.
func sleepConflictNote(cup services.CUPSEntry, code string) string {
	read := oneLine(cup.Name)
	if obs := oneLine(cup.Observations); obs != "" {
		read += " — " + obs
	}
	return fmt.Sprintf("POSIBLE MALA LECTURA DEL CUPS: la orden quedó con %s y dice «%s». 891704 es la polisomnografía y "+
		"891703 la titulación de CPAP: difieren en un dígito. Verifica en la orden cuál es y devuelve los CUPS correctos.", code, read)
}

// sleepNoCoverageEscalation manda al asesor un estudio de sueño que el contrato del paciente no trae, en vez
// de ofrecerlo como particular: su entidad puede tener otro contrato que sí lo cubre.
func sleepNoCoverageEscalation(sess *session.Session, code, source string) *sm.StateResult {
	observability.Emit(observability.TraceSession(sess.ID), "agendar", "coverage_escalated",
		observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"cups": code, "source": source}})
	return sm.NewResult(sm.StateEscalateToAgent).
		WithEscalationText("", "Te comunicamos con un agente para gestionar tu cita.").
		WithContext(sm.CtxEscalationReason, sm.EscalationReasonNoCoverage).
		WithContext("escalation_note", fmt.Sprintf(
			"El contrato %s del paciente no trae tarifa para %s: revisa si su entidad tiene otro contrato que cubra este estudio.",
			effectiveContract(sess), code)).
		WithEvent("coverage_no_convenio", map[string]interface{}{"cup": code, "source": source})
}
