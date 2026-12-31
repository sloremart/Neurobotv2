package handlers

import (
	"context"
	"fmt"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// nowFunc is the clock used by business-hours check. Override in tests.
var nowFunc = time.Now

// RegisterGreetingHandlers registra CHECK_BUSINESS_HOURS, GREETING, MAIN_MENU, OUT_OF_HOURS, OUT_OF_HOURS_MENU
func RegisterGreetingHandlers(m *sm.Machine, cfg *config.Config, locationRepo LocationReader) {
	m.Register(sm.StateCheckBusinessHours, checkBusinessHoursHandler(cfg))
	m.Register(sm.StateOutOfHours, outOfHoursHandler(cfg))
	m.Register(sm.StateOutOfHoursMenu, forgetMenuUnread(outOfHoursMenuHandler(cfg, locationRepo)))
	// Las salidas ofrecidas son las filas del menú: la de imágenes solo existe con IMAGING_RESULTS_URL.
	oohOptions := []sm.ReturnOption{payloadOption("Resultados de estudios", "ooh_resultados")}
	if imagingEnabled(cfg) {
		oohOptions = append(oohOptions, payloadOption("Resultados de imágenes", "ooh_imagenes"))
	}
	sm.RegisterStaticReturnMenu(sm.StateOutOfHoursMenu, append(oohOptions,
		payloadOption("Ver ubicaciones", "ooh_ubicacion"),
		payloadOption("Cómo usar el bot", "ooh_ayuda"),
	)...)
	m.Register(sm.StateGreeting, greetingHandler(cfg))
	// Salidas del agente de Néctar desde el menú: las opciones del menú del paciente. Se
	// retoma en MAIN_MENU con la opción como dato (igual que `/bot resume MAIN_MENU agendar`)
	// para que mainMenuHandler fije el contexto de cada flujo.
	mainOptions := []sm.ReturnOption{
		payloadOption("Agendar cita", "agendar"),
		payloadOption("Citas programadas", "consultar"),
		payloadOption("Medicamentos", "medicamentos"),
		payloadOption("Resultados de estudios", "resultados"),
	}
	validIDs := []string{"medicamentos", "agendar", "consultar", "resultados"}
	if imagingEnabled(cfg) {
		mainOptions = append(mainOptions, payloadOption("Resultados de imágenes", "imagenes"))
		validIDs = append(validIDs, "imagenes")
	}
	sm.RegisterStaticReturnMenu(sm.StateMainMenu, append(mainOptions,
		payloadOption("Atención al usuario (SIAU)", "siau"),
		payloadOption("Ubicación", "ubicacion"),
		payloadOption("Ayuda", "ayuda"),
	)...)
	m.RegisterWithConfig(sm.StateMainMenu, sm.HandlerConfig{
		InputType: sm.InputButton,
		Options:   append(validIDs, "siau", "ubicacion", "ayuda"),
		// Texto simple («quiero agendar», «mis citas») = la fila correspondiente, solo de las ofrecidas.
		TextToOption: mainMenuTextToOption(append(append([]string{}, validIDs...), "siau", "ubicacion")),
		RetryPrompt: func(sess *session.Session, result *sm.StateResult) {
			list := buildMainMenuList(cfg, sess)
			list.Body = "Por favor selecciona una opción del menú.\n\n" + list.Body
			result.Messages = append(result.Messages, list)
		},
		Handler: forgetMenuUnread(mainMenuHandler(cfg)),
	})
	// Automático: valida el contrato SANITAS REAL del paciente ya identificado (no autodeclarado) y
	// bifurca a canal externo (link wa.me) o escalación a agente.
	m.Register(sm.StateMedicationCheckSanitas, medicationCheckSanitasHandler(cfg))
	m.Register(sm.StateShowHelp, showHelpHandler(cfg))
}

// OpenNow dice si el centro está abierto ahora (main lo cablea en la máquina, Machine.SetOpenNow).
func OpenNow(cfg *config.Config) bool { return businessHoursOpen(cfg) }

// EL HORARIO SALE DEL PROVEEDOR (cfg.Hours()): el de siempre (L-V 7:00-17:59, Sáb 7:00-11:59,
// config.DefaultBusinessHours) o, con NECTAR_SCHEDULE_ENABLED, el último que Néctar publicó, con
// sus festivos. Todas las decisiones de abajo —atender, el gate de la escalación, la cola del
// próximo día hábil, su vencimiento y el texto al paciente— leen esa misma fuente, y cada
// decisión toma UNA lectura (un refresco a mitad no puede mezclar dos horarios).

// businessHoursOpen reporta si el centro está abierto AHORA (reloj America/Bogota vía nowFunc).
// TESTING_ALWAYS_OPEN lo fuerza a true. Compartido por CHECK_BUSINESS_HOURS y el gate de
// escalación (una escalación nocturna nace condenada al no-show — nadie la va a atender — y fue
// una de las condiciones del incidente 11/12-ago-2026).
func businessHoursOpen(cfg *config.Config) bool {
	if cfg != nil && cfg.TestingAlwaysOpen {
		return true
	}
	return cfg.Hours().Open(nowFunc())
}

// BusinessHoursDescription es el horario de atención EN PALABRAS: el mismo de businessHoursOpen.
// Lo nombran el aviso de la cola del próximo día hábil y el de la cola vencida (worker).
func BusinessHoursDescription(cfg *config.Config) string {
	return cfg.Hours().Describe()
}

// noAgentsText es el desvío de la escalación cuando no hay asesores o el horario está cerrado,
// con el horario vigente en negrilla. Con el horario de siempre es, letra por letra, el texto que
// el bot ha mandado siempre.
//
// Con el horario cerrado toda la semana no hay horario que nombrar: se le pide volver más tarde.
func noAgentsText(cfg *config.Config) string {
	hours := cfg.Hours().DescribeEmphasized()
	if hours == "" {
		return "En este momento no hay asesores disponibles. 🕐\n\n" +
			"Por favor escríbenos más tarde y con gusto te ayudamos. 😊"
	}
	return "En este momento no hay asesores disponibles. 🕐\n\nTe atendemos en horario de " +
		hours + " Por favor escríbenos en ese horario y con gusto te ayudamos. 😊"
}

// outOfHoursNotice explica en el saludo fuera de horario por qué el menú es más corto (R1.9 de las
// pruebas del flujo completo, 2026-11-30: el saludo era igual al de siempre y el paciente no sabía
// por qué no podía agendar).
func outOfHoursNotice(cfg *config.Config) string {
	notice := "⏰ En este momento estamos *fuera de nuestro horario de atención*."
	if hours := cfg.Hours().DescribeEmphasized(); hours != "" {
		notice += " Atendemos " + hours
	}
	return notice + " Mientras tanto puedes consultar tus resultados, nuestras sedes o la guía del bot; " +
		"para agendar o hablar con un asesor, escríbenos en ese horario."
}

// noAgentsDivertText es el aviso del desvío por falta de asesores. Fuera de horario da el horario de
// atención (noAgentsText); DENTRO del horario, sin nadie conectado, pide volver a escribir en unos
// minutos: el texto con el horario sonaba a «estamos cerrados» (menor de las pruebas del flujo
// completo, 2026-11-30).
func noAgentsDivertText(cfg *config.Config, gate string) string {
	if gate == gateOutOfHours {
		return noAgentsText(cfg)
	}
	return "En este momento no hay asesores disponibles. 🕐\n\n" +
		"Por favor escríbenos de nuevo en unos minutos y con gusto te ayudamos. 😊"
}

// minutesToClose son los minutos que le quedan a la jornada vigente en t, o 0 si está cerrado.
func minutesToClose(h config.BusinessHours, t time.Time) int {
	return h.MinutesToClose(t)
}

// nextBusinessOpen es la apertura en la que una persona puede atender lo que llega en `now`:
// con el centro abierto es `now` mismo; cerrado, la próxima apertura (en la zona de `now`).
func nextBusinessOpen(h config.BusinessHours, now time.Time) time.Time {
	if minutesToClose(h, now) > 0 {
		return now
	}
	return h.NextOpen(now)
}

// QueuedWaitEnd es hasta cuándo espera lo que se encola en `t`: la primera apertura DESPUÉS de
// la jornada vigente. Cerrado coincide con nextBusinessOpen; abierto (el margen antes del
// cierre) es la apertura siguiente al cierre, no `t` — si no, la espera de una escalación
// encolada en el margen terminaría en el mismo instante de encolarse.
//
// Lo usan la cola (cuánto falta para que alguien lo tome), el vencimiento extendido de la sesión
// y la caducidad de la exención de la escalación encolada (session.InactivityDeps.NextOpen).
func QueuedWaitEnd(cfg *config.Config, t time.Time) time.Time {
	return queuedWaitEnd(cfg.Hours(), t)
}

func queuedWaitEnd(h config.BusinessHours, t time.Time) time.Time {
	if left := minutesToClose(h, t); left > 0 {
		closing := t.Truncate(time.Minute).Add(time.Duration(left) * time.Minute)
		return nextBusinessOpen(h, closing)
	}
	return nextBusinessOpen(h, t)
}

// Motivos por los que una escalación queda para el próximo día hábil. Viajan como attr `motivo`
// del evento escalacion/encolada_proximo_dia: el margen se puede mover
// (BUSINESS_HOURS_CLOSE_MARGIN_MIN), la noche no.
//
// queueReasonFarOpen no es un motivo de COLA sino de DESVÍO: la ventana está activa, pero abrir
// queda tan lejos que encolar no serviría (BUSINESS_HOURS_QUEUE_MAX_WAIT_MIN). Viaja como attr
// del evento del desvío, escalacion/escalation_no_agents.
const (
	queueReasonMargin  = "margen"
	queueReasonClosed  = "fuera_de_horario"
	queueReasonFarOpen = "apertura_lejana"
)

// escalationQueue es lo que el horario dice de la escalación que se está decidiendo AHORA.
//
// window y queue NO son lo mismo: hay una franja —el fin de semana— en la que el caso ya no le
// cabe hoy a ninguna persona (window) y sin embargo tampoco se encola (queue), porque el asesor
// lo tomaría fuera de la ventana de 24 h de WhatsApp. Ahí vuelve el desvío de siempre.
type escalationQueue struct {
	window bool
	queue  bool
	// reason es por qué no le cabe hoy (margen / fuera_de_horario) cuando window; "" si no.
	reason string
}

// farOpen dice que la ventana está activa pero la apertura queda demasiado lejos: el caso NO se
// encola y se desvía.
func (q escalationQueue) farOpen() bool { return q.window && !q.queue }

// nextBusinessDayQueue dice si lo que se escale AHORA lo va a atender una persona el próximo día
// hábil, por cuál de los dos motivos, y si esa espera es lo bastante corta para encolarlo.
// `window` = cerrado o faltan ≤ BusinessHoursCloseMarginMin para cerrar; `queue` = window y la
// espera hasta la apertura ≤ BusinessHoursQueueMaxWaitMin.
//
// El BOT no cambia: sigue atendiendo hasta el cierre exacto (businessHoursOpen). Esto solo
// gobierna lo que depende de un asesor humano. TESTING_ALWAYS_OPEN lo apaga, igual que apaga el
// horario: si no, cada prueba que lo enciende encolaría según la hora a la que corriera la suite.
func nextBusinessDayQueue(cfg *config.Config) escalationQueue {
	if cfg == nil || cfg.TestingAlwaysOpen {
		return escalationQueue{}
	}
	now := nowFunc()
	h := cfg.Hours()
	left := minutesToClose(h, now)
	if left > cfg.BusinessHoursCloseMarginMin {
		return escalationQueue{}
	}
	q := escalationQueue{window: true, reason: queueReasonClosed}
	if left > 0 {
		q.reason = queueReasonMargin
	}
	maxWait := time.Duration(cfg.BusinessHoursQueueMaxWaitMin) * time.Minute
	// Un horario que no abre nunca (Néctar publicó cero ventanas) da una espera que no termina
	// después de `now`: no se encola —quedaría encolado sin fin—, se desvía como la apertura
	// lejana. Con el horario de siempre la espera termina siempre después de `now`.
	end := queuedWaitEnd(h, now)
	q.queue = cfg.BusinessHoursQueueMaxWaitMin > 0 && end.After(now) && end.Sub(now) <= maxWait
	return q
}

// CHECK_BUSINESS_HOURS (automático)
func checkBusinessHoursHandler(cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		if !businessHoursOpen(cfg) {
			now := nowFunc()
			return sm.NewResult(sm.StateOutOfHours).
				WithEvent("out_of_hours", map[string]interface{}{
					"day":  now.Weekday().String(),
					"hour": now.Hour(),
				}), nil
		}
		return sm.NewResult(sm.StateGreeting), nil
	}
}

// welcomeText presenta al bot y da el aviso de tratamiento de datos (Ley 1581 de 2012). Lo comparten el saludo,
// el menú fuera de horario y el paso desde una llamada (VoiceHandoffInterceptor), que se salta el saludo.
func welcomeText(cfg *config.Config) string {
	return fmt.Sprintf("Soy *%s*, tu asistente virtual de *%s*.\n\n"+
		"Antes de continuar, ten en cuenta que al seguir conversando aceptas "+
		"el tratamiento de tus datos personales conforme a nuestra Política de "+
		"Protección de Datos (Ley 1581 de 2012), disponibles en www.neuroelectrodx.com. "+
		"También podemos usar inteligencia artificial para ayudarte a completar tus datos.\n\n"+
		"Podrás ejercer tus derechos de acceso, rectificación o supresión en cualquier momento.",
		cfg.BotName, cfg.CenterName)
}

// OUT_OF_HOURS (automático) — muestra bienvenida fuera de horario con menú interactivo (3 opciones).
// Bird V2: list with Consultar Resultados + Ubicacion + Ayuda (no agendar/consultar citas fuera de horario).
func outOfHoursHandler(cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		r := sm.NewResult(sm.StateOutOfHoursMenu)
		if announcement := announcementFor(cfg, sess); announcement != "" {
			r.WithText(announcement)
		}
		return r.
			WithList(welcomeText(cfg)+"\n\n"+outOfHoursNotice(cfg)+"\n\n¿En qué puedo ayudarte hoy?", "Ver opciones",
				sm.ListSection{
					Title: "Opciones disponibles",
					Rows:  buildOutOfHoursRows(cfg),
				}).
			WithEvent("out_of_hours_menu_shown", nil), nil
	}
}

// OUT_OF_HOURS_MENU (interactivo) — procesa selección del menú fuera de horario.
// Muestra resultados, ubicaciones o ayuda y termina la conversación (excepto ayuda que vuelve al menú OOH).
func outOfHoursMenuHandler(cfg *config.Config, locationRepo LocationReader) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, outOfHoursOptionIDs(cfg)...)
		if result != nil {
			// El centro ya abrió desde que vio este menú: saludo y menú completo, sin gastar reintentos.
			if businessHoursOpen(cfg) {
				sess.RetryCount = 0
				return sm.NewResult(sm.StateCheckBusinessHours).WithEvent("ooh_menu_now_open", nil), nil
			}
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			// Clear default error text — combine into list body (1 message)
			result.Messages = nil
			result.Messages = append(result.Messages, &sm.ListMessage{
				Body:  "Por favor selecciona una opción.\n\n¿En qué puedo ayudarte hoy?",
				Title: "Ver opciones",
				Sections: []sm.ListSection{{
					Title: "Opciones disponibles",
					Rows:  buildOutOfHoursRows(cfg),
				}},
			})
			return result, nil
		}

		switch selected {
		case "ooh_resultados":
			// Los resultados no dependen del horario: con la función encendida entra al mismo flujo
			// que el menú principal.
			if resultsFeatureOn(cfg, sess) {
				return sm.NewResult(sm.StateResultsStart).
					WithClearCtx(sm.CtxMedicationCase).
					WithEvent("ooh_results_flow", nil), nil
			}
			text := "Ingresa a nuestra página: https://neuroelectrodx.com/\n\n" +
				"En el siguiente video encontrarás el paso a paso para descargar tus resultados.\n" +
				"https://www.youtube.com/watch?v=kEx51t6OlyQ"
			if cfg.ResultsURL != "" {
				text = fmt.Sprintf("Ingresa a nuestra página: %s\n\n"+
					"En el siguiente video encontrarás el paso a paso para descargar tus resultados.\n"+
					"https://www.youtube.com/watch?v=kEx51t6OlyQ", cfg.ResultsURL)
			}
			return sm.NewResult(sm.StateTerminated).
				WithText(text).
				WithEvent("ooh_results_shown", nil), nil

		case "ooh_imagenes":
			return sm.NewResult(sm.StateTerminated).
				WithText(imagingResultsText(cfg.ImagingResultsURL)).
				WithEvent("imaging_link_sent", map[string]interface{}{"source": "ooh"}), nil

		case "ooh_ubicacion":
			text := buildLocationsText(ctx, locationRepo)
			return sm.NewResult(sm.StateTerminated).
				WithText(text).
				WithEvent("ooh_locations_shown", nil), nil

		case "ooh_ayuda":
			return sm.OutOfHoursHelpResult(), nil
		}

		return nil, fmt.Errorf("unreachable: selected=%s", selected)
	}
}

// buildOutOfHoursRows arma las filas del menú fuera de horario: los resultados no dependen del
// horario. La de imágenes solo sale con IMAGING_RESULTS_URL.
func buildOutOfHoursRows(cfg *config.Config) []sm.ListRow {
	rows := []sm.ListRow{
		{ID: "ooh_resultados", Title: "📋 Resultados estudios", Description: "Electromiografías, EEG, polisomnografías y más"},
	}
	if imagingEnabled(cfg) {
		rows = append(rows, sm.ListRow{ID: "ooh_imagenes", Title: "🩻 Resultados imágenes", Description: "TAC, resonancia, rayos X y más"})
	}
	return append(rows,
		sm.ListRow{ID: "ooh_ubicacion", Title: "Ubicación", Description: "Conoce nuestras sedes"},
		sm.ListRow{ID: "ooh_ayuda", Title: "Cómo usar el bot", Description: "Guía rápida de cómo interactuar conmigo"},
	)
}

// outOfHoursOptionIDs son los IDs que el menú fuera de horario acepta, los mismos de sus filas.
func outOfHoursOptionIDs(cfg *config.Config) []string {
	rows := buildOutOfHoursRows(cfg)
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}

// imagingEnabled dice si la opción de resultados de imágenes está activa (hay portal configurado).
func imagingEnabled(cfg *config.Config) bool {
	return cfg != nil && cfg.ImagingResultsURL != ""
}

// buildLocationsText creates location text from DB or fallback.
func buildLocationsText(ctx context.Context, locationRepo LocationReader) string {
	if locationRepo != nil {
		locations, err := locationRepo.FindActive(ctx)
		if err == nil && len(locations) > 0 {
			text := ""
			for i, loc := range locations {
				if i > 0 {
					text += "\n"
				}
				text += fmt.Sprintf("*%s* %s\n", loc.Name, loc.Address)
				if loc.GoogleMapsURL != "" {
					text += loc.GoogleMapsURL + "\n"
				}
				if loc.Phone != "" {
					text += fmt.Sprintf("Tel: %s\n", loc.Phone)
				}
			}
			return text
		}
	}
	return "Actualmente no tenemos sedes configuradas. Comunícate con un agente para más información."
}

// announcementFor es el anuncio de la línea nueva para el saludo de esta sesión: en la de Bird, y en
// las de Néctar que son de la línea vieja (el paciente conversó por el número viejo, así que se le
// avisa del nuevo). Las de la línea principal de Néctar ya están en la línea nueva: sin anuncio.
// Solo con NEW_LINE_ANNOUNCEMENT puesta y solo con el puente de Néctar armado: volver a Bird
// (NECTAR_BASE_URL vacía) lo apaga sin tocar la variable. Va como texto ANTES del menú;
// CoalesceMessages lo antepone al body si cabe.
func announcementFor(cfg *config.Config, sess *session.Session) string {
	if cfg.NewLineAnnouncement == "" || !cfg.NectarBridgeArmed {
		return ""
	}
	if session.IsNectarSession(sess.PhoneNumber) && sess.NectarLine != string(nectar.LineLegacy) {
		return ""
	}
	return cfg.NewLineAnnouncement
}

// GREETING (automático) — envía bienvenida + lista del menú (5 opciones Bird V2).
// Si la sesión tiene post_confirmed=1 (paciente que acaba de confirmar cita vía notificación),
// se omite el texto de privacidad y se muestra solo el menú principal.
func greetingHandler(cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		r := sm.NewResult(sm.StateMainMenu).
			WithClearCtx("post_confirmed").
			WithEvent("greeting_sent", nil)
		list := buildMainMenuList(cfg, sess)

		if sess.GetContext("post_confirmed") != "1" {
			list.Body = welcomeText(cfg) + "\n\n" + list.Body
			if announcement := announcementFor(cfg, sess); announcement != "" {
				r.WithText(announcement)
			}
		}

		r.Messages = append(r.Messages, list)
		return r, nil
	}
}

// MAIN_MENU — solo lógica de negocio (validación declarativa en RegisterWithConfig).
func mainMenuHandler(cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		selected := sm.ValidatedPayload(ctx)

		switch selected {
		case "medicamentos":
			// Reutiliza el flujo de agendar para IDENTIFICAR/crear al paciente y resolver su contrato;
			// la bandera medication_flow desvía a la validación de medicamentos al llegar a la orden
			// (askMedicalOrderHandler), en vez de pedir la orden. Así se valida SANITAS con el contrato
			// real (no autodeclarado).
			return startAgendarFlow(sm.NewResult(sm.StateAskClientType)).
				WithContext("medication_flow", "1").
				WithClearCtx(sm.CtxMedicationCase). // hasta identificar al paciente, el equipo de siempre
				WithEvent("menu_selected", map[string]interface{}{"option": "medicamentos"}), nil
		case "consultar":
			return sm.NewResult(sm.StateAskDocumentType).
				WithContext("menu_option", "consultar").
				WithClearCtx(sm.CtxMedicationCase).
				WithText(docTypeMenuText()).
				WithEvent("menu_selected", map[string]interface{}{"option": "consultar"}), nil
		case "agendar":
			// Bird V2: entity type selection BEFORE document entry. Limpia medication_flow por si el
			// paciente venía de un intento de medicamentos abandonado (evita desviar el agendar normal).
			return startAgendarFlow(sm.NewResult(sm.StateAskClientType)).
				WithClearCtx("medication_flow", sm.CtxMedicationCase).
				WithEvent("menu_selected", map[string]interface{}{"option": "agendar"}), nil
		case "resultados":
			// Con la función encendida, la verificación por documento y fecha de nacimiento; si no,
			// el enlace de siempre.
			if resultsFeatureOn(cfg, sess) {
				return sm.NewResult(sm.StateResultsStart).
					WithClearCtx(sm.CtxMedicationCase).
					WithEvent("menu_selected", map[string]interface{}{"option": "resultados"}), nil
			}
			return sm.NewResult(sm.StateShowResults).
				WithClearCtx(sm.CtxMedicationCase).
				WithEvent("menu_selected", map[string]interface{}{"option": "resultados"}), nil
		case "imagenes":
			return sm.NewResult(sm.StateShowImaging).
				WithEvent("menu_selected", map[string]interface{}{"option": "imagenes"}), nil
		case "siau":
			if !siauOffered(cfg, sess) {
				// Pedida en un chat de Bird (menú viejo o «tengo una queja»): no se escala en Bird.
				r := sm.NewResult(sm.StateMainMenu).WithText(siauNewLineText(cfg)).
					WithEvent("menu_selected", map[string]interface{}{"option": "siau", "redirected": "new_line"})
				r.Messages = append(r.Messages, buildMainMenuList(cfg, sess))
				return r, nil
			}
			// Escalación pedida por el paciente: el motivo `siau` cuenta para el tope y elige el equipo.
			return sm.NewResult(sm.StateEscalateToAgent).
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonSIAU).
				WithContext(sm.CtxPatientAskedForAgent, "1").
				WithEscalationText("", siauNoticeText+siauNoticePromise).
				WithEvent("siau_requested", nil).
				WithEvent("menu_selected", map[string]interface{}{"option": "siau"}), nil
		case "ubicacion":
			return sm.NewResult(sm.StateShowLocations).
				WithEvent("menu_selected", map[string]interface{}{"option": "ubicacion"}), nil
		case "ayuda":
			return sm.MainMenuHelpResult(), nil
		}

		return nil, fmt.Errorf("unreachable: selected=%s", selected)
	}
}

// startAgendarFlow adjunta el primer paso del flujo de agendar (selección de tipo de entidad). Se reutiliza
// desde el menú (opción "agendar") y desde PhotoIntentInterceptor (una foto en el menú = intención de agendar).
func startAgendarFlow(r *sm.StateResult) *sm.StateResult {
	return r.
		WithClearCtx(sm.CtxOrderReading). // otra orden: lo que pasó con la anterior no es suyo
		WithClearCtx(emgDepKeys...).
		WithClearCtx(ctxEmgFirstOrderLeft).
		WithContext("menu_option", "agendar").
		WithList("Selecciona el tipo de entidad a la que perteneces", "Tipo de entidad",
			sm.ListSection{
				Title: "Tipos de entidad",
				Rows:  buildEntityTypeRows(),
			})
}

// MEDICATION_CHECK_SANITAS (automático) — se llega tras identificar/crear al paciente (flujo de
// agendar reutilizado). Valida el contrato permitido (Sanitas 4/5/6/7, Capital Salud 14, FOMAG 21):
//   - Contrato no permitido → informa y vuelve al menú.
//   - Contrato permitido → continúa al flujo automático: MEDICATION_CHECK_EXCEL.
func medicationCheckSanitasHandler(cfg *config.Config) sm.StateHandler {
	return func(_ context.Context, sess *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
		if !services.IsMedicationAllowedContract(sess.GetContext("patient_contract")) {
			list := buildMainMenuList(cfg, sess)
			list.Body = "Por ahora el servicio de *Aplicación de medicamentos* está disponible para afiliados a *SANITAS*, *CAPITAL SALUD* y *FOMAG*.\n\n" + list.Body
			r := sm.NewResult(sm.StateMainMenu).
				WithClearCtx("medication_flow").
				WithContext(sm.CtxMedicationResult, sm.MedicationNotCovered).
				WithEvent("medication_not_sanitas", map[string]interface{}{"contract": sess.GetContext("patient_contract")})
			r.Messages = append(r.Messages, list)
			return r, nil
		}

		docs := "Perfecto ✅. Para tu solicitud de *Aplicación de medicamentos* ten a la mano estos documentos:\n\n" +
			"• Historia clínica\n" +
			"• Orden médica\n" +
			"• Autorización vigente\n\n"

		return sm.NewResult(sm.StateMedicationCheckExcel).
			WithText(docs+"Vamos a verificar tu medicamento en nuestro listado. Un momento... 🔍").
			WithEvent("medication_sanitas_confirmed", nil), nil
	}
}

// siauNoticeText es lo que ve el paciente al pedir Atención al usuario (SIAU).
// siauNoticePromise es su promesa. Los dos van marcados como promesa: si no hay asesores, el desvío
// quita el aviso entero (el título solo quedaba suelto, M6 de la revisión final).
const (
	siauNoticeText    = "🧑‍💼 *Atención al usuario (SIAU)*\n"
	siauNoticePromise = "Te comunico con nuestra área de atención al usuario. Escribe tu consulta, sugerencia o queja."
)

// siauOffered dice si el menú de esta sesión ofrece SIAU. Mientras conviven las dos líneas
// (decisión del dueño, 2026-12-16), SIAU se atiende solo por Néctar: con el puente armado, un chat
// del número de Bird no la ve. Sin puente (vuelta atrás a Bird) todo se atiende en Bird y sí la ve.
func siauOffered(cfg *config.Config, sess *session.Session) bool {
	return cfg == nil || !cfg.NectarBridgeArmed || sess == nil || session.IsNectarSession(sess.PhoneNumber)
}

// siauNewLineText es lo que lee quien pide SIAU en un chat de Bird con el puente armado.
func siauNewLineText(cfg *config.Config) string {
	text := siauNoticeText + "La atención al usuario ya no se atiende por este número: escríbenos por nuestro nuevo número de WhatsApp."
	if cfg != nil && cfg.NewLineAnnouncement != "" {
		text += "\n\n" + cfg.NewLineAnnouncement
	}
	return text
}

// buildMainMenuList arma el menú principal: 8 opciones, 7 sin IMAGING_RESULTS_URL (cfg nil = sin
// imágenes), una menos en un chat de Bird con el puente armado (sin SIAU, siauOffered).
func buildMainMenuList(cfg *config.Config, sess *session.Session) *sm.ListMessage {
	rows := []sm.ListRow{
		{ID: "medicamentos", Title: "💉 Aplicar medicamentos", Description: "Atención personalizada con un agente (SANITAS)"},
		{ID: "agendar", Title: "Agendar cita", Description: "Si buscas una cita como particular o cuentas con una orden de tu IPS"},
		{ID: "consultar", Title: "Citas Programadas", Description: "Consulta, confirma o cancela tus citas"},
		{ID: "resultados", Title: "📋 Resultados estudios", Description: "Electromiografías, EEG, polisomnografías y más"},
	}
	if imagingEnabled(cfg) {
		rows = append(rows, sm.ListRow{ID: "imagenes", Title: "🩻 Resultados imágenes", Description: "TAC, resonancia, rayos X y más"})
	}
	if siauOffered(cfg, sess) {
		rows = append(rows, sm.ListRow{ID: "siau", Title: "🙋 Atención al usuario", Description: "SIAU: consultas, sugerencias y quejas"})
	}
	rows = append(rows,
		sm.ListRow{ID: "ubicacion", Title: "Ubicación", Description: "Conoce nuestras sedes"},
		sm.ListRow{ID: "ayuda", Title: "Cómo usar el bot", Description: "Guía rápida de cómo interactuar conmigo"},
	)
	return &sm.ListMessage{
		Body:  "¿En qué puedo ayudarte hoy?",
		Title: "Ver opciones",
		Sections: []sm.ListSection{{
			Title: "Menú principal",
			Rows:  rows,
		}},
	}
}

// buildEntityTypeRows creates list rows for the 6 entity type options.
func buildEntityTypeRows() []sm.ListRow {
	rows := make([]sm.ListRow, 6)
	for i := 1; i <= 6; i++ {
		rows[i-1] = sm.ListRow{
			ID:          fmt.Sprintf("ct_%d", i),
			Title:       domain.EntityCategoryLabels[i],
			Description: "",
		}
	}
	return rows
}

// helpHoursBlock es el cierre de la guía con el horario de atención. Con el horario de siempre es
// el texto de siempre, letra por letra; con otro horario vigente (el publicado en Néctar) nombra
// ese; cerrado toda la semana no hay horario que mostrar y la guía termina antes.
func helpHoursBlock(cfg *config.Config) string {
	h := cfg.Hours()
	if h.SameAsDefault() {
		return "\n\n*Horario de atención:*\n" +
			"Lunes a viernes: 7:00 AM - 6:00 PM\n" +
			"Sábados: 7:00 AM - 12:00 PM"
	}
	if hours := h.Describe(); hours != "" {
		return "\n\n*Horario de atención:*\n" + hours
	}
	return ""
}

// SHOW_HELP (automático) — muestra guia de uso del bot y vuelve al menu correspondiente.
// Si viene del menú fuera de horario (help_source=ooh), vuelve a OUT_OF_HOURS_MENU.
// Si viene del menú principal, vuelve a MAIN_MENU.
func showHelpHandler(cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		msg1 := "📋 *GUÍA RÁPIDA DEL BOT*\n\n" +
			"Soy tu asistente virtual para gestionar citas médicas por WhatsApp. " +
			"Esto es lo que puedo hacer:\n\n" +
			"*1. Agendar cita*\n" +
			"Seleccionas tu tipo de entidad (EPS, particular, etc.), " +
			"ingresas tu documento, y envías una foto de tu orden médica. " +
			"Yo la leo automáticamente y te muestro los horarios disponibles.\n\n" +
			"*2. Consultar citas*\n" +
			"Ingresas tu documento y te muestro tus citas programadas. " +
			"Puedes confirmarlas o cancelarlas.\n\n" +
			"*3. Consultar resultados*\n" +
			"Te comparto el enlace para descargar tus resultados médicos.\n\n" +
			"*4. Ubicación*\n" +
			"Te muestro las direcciones de nuestras sedes con enlace a Google Maps."

		msg2 := "💡 *CONSEJOS PARA USAR EL BOT*\n\n" +
			"• *Documento:* Ingresa solo números, sin puntos ni espacios\n" +
			"• *Orden médica:* Envía una foto clara donde se lean bien los procedimientos\n" +
			"• *Seleccionar opciones:* Cuando te muestre una lista, toca el botón para ver las opciones\n" +
			"• *Horarios:* Te mostraré los horarios disponibles más cercanos. Si no hay, puedes quedar en lista de espera\n" +
			"• *Volver al menú:* Escribe *menú* o *0* en cualquier momento para volver al inicio\n\n" +
			"Si en algún momento necesitas ayuda humana, el bot te conectará con un agente." +
			helpHoursBlock(cfg)

		// Auto-close: combinar ambos mensajes y cerrar sesion
		if sess.GetContext("help_source") == "ooh" {
			return buildAutoCloseResult(msg1+"\n\n"+msg2).
				WithClearCtx("help_source").
				WithEvent("help_shown", nil), nil
		}

		return buildAutoCloseResult(msg1+"\n\n"+msg2).
			WithEvent("help_shown", nil), nil
	}
}

// forgetMenuUnread olvida lo que el menú no entendió (CtxMenuUnread) cuando el paciente ya eligió otra cosa; si
// escala (SIAU), lo conserva para el asistente. Lo guardado de una orden de EMG a medias se olvida siempre.
func forgetMenuUnread(h sm.StateHandler) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		res, err := h(ctx, sess, msg)
		if res != nil && res.NextState != sm.StateEscalateToAgent && res.UpdateCtx[sm.CtxMenuUnread] == "" {
			res.WithClearCtx(sm.CtxMenuUnread)
		}
		if res != nil {
			res.WithClearCtx(emgDepKeys...).WithClearCtx(ctxEmgFirstOrderLeft)
		}
		return res, err
	}
}
