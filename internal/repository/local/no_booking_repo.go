package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// Conversaciones que intentaron agendar y se fueron sin cita (spec
// docs/superpowers/specs/2026-12-15-revision-chats-sin-cita-design.md). Solo lectura: alimenta
// GET /api/internal/sessions/sin-cita, que la skill local revisar-dia-sin-cita clasifica.

// maxOrderCups es el tope de códigos de la orden que se devuelven por conversación.
const maxOrderCups = 20

// noBookingEntryTypes son los chat_events que abren el flujo de agendar, con su tipo de entrada.
// menu_selected solo cuenta con option=agendar (se mira en entryFromEvent). photo_first_message NO:
// solo guarda la foto y muestra el menú; si luego elige agendar entra por menu_selected.
var noBookingEntryTypes = map[string]string{
	"menu_selected":                     "menu",
	"photo_intent_scheduling":           "foto",
	"voice_handoff_resumed":             "voz",
	"waiting_list_schedule_accepted":    "lista_espera",
	"waiting_list_selected":             "lista_espera",
	"appointment_reschedule_started":    "reprogramar",
	"notification_reschedule_confirmed": "reprogramar",
	"notif_pending_reschedule":          "reprogramar",
	"notif_reschedule_select":           "reprogramar",
}

// entryFromEvent dice por dónde entró la conversación al flujo de agendar, o "" si el evento no es
// una entrada.
func entryFromEvent(eventType string, data map[string]interface{}) string {
	entry := noBookingEntryTypes[eventType]
	if eventType == "menu_selected" {
		if opt, _ := data["option"].(string); opt != "agendar" {
			return ""
		}
	}
	return entry
}

// orderCupsCodes saca los códigos de la orden de ocr_cups_json (sin los nombres leídos, que pueden
// traer el diagnóstico). JSON roto → nil.
func orderCupsCodes(ocrCupsJSON string) []string {
	var cups []struct {
		Code string `json:"cups_code"`
	}
	if err := json.Unmarshal([]byte(ocrCupsJSON), &cups); err != nil {
		return nil
	}
	var codes []string
	for _, c := range cups {
		if code := strings.TrimSpace(c.Code); code != "" && len(codes) < maxOrderCups {
			codes = append(codes, code)
		}
	}
	return codes
}

// noBookingBatch son los ids por consulta IN (variable para probar varios lotes con pocos datos).
var noBookingBatch = 500

const (
	noBookingLastEvents = 10
	noBookingFlowEvents = 30
)

// noBookingFlows son los flujos de la traza que se devuelven (los demás no explican un rechazo al agendar).
var noBookingFlows = []string{"agendar", "identificacion", "entidad", "escalacion", "recuperacion"}

// NoBookingSession son los hechos del final de una conversación que intentó agendar y quedó sin cita
// (o con procedimientos pendientes tras su última cita). Datos crudos: el handler los filtra.
type NoBookingSession struct {
	SessionID           string
	Phone               string // crudo; el handler lo enmascara
	Status              string // sessions.status
	FinalState          string // sessions.current_state (el cierre por inactividad no lo cambia)
	RetryCount          int    // sessions.retry_count: chat_events NO guarda las transiciones de paso
	Entry               string // menu | foto | voz | lista_espera | reprogramar
	EntryAt             time.Time
	StartedAt           time.Time
	LastActivityAt      time.Time
	PendingAfterBooking bool     // su último booking_success trae next_procedure=true
	BookedCups          []string // cups_code de cada booking_success, en orden
	BookedLaterSameDay  bool     // el mismo contacto agendó en otra sesión ese día, después de entrar
	LastBotMsg          string   // session_context.last_bot_msg, crudo
	// NameWords son las palabras del nombre del paciente (sessions.patient_name y los reg_* del
	// registro). NUNCA salen de la API: solo sirven para omitir un last_bot_msg que las contenga.
	NameWords   []string
	OrderCups   []string // códigos de ocr_cups_json (máx. 20)
	LastEvents  []ChatEvent
	FlowEvents  []domain.FlowEvent
	Escalations []EscalationRecord
}

// NoBookingRepo lee las conversaciones que intentaron agendar y quedaron sin cita.
type NoBookingRepo struct {
	db *sql.DB
}

// NewNoBookingRepo crea el repositorio.
func NewNoBookingRepo(db *sql.DB) *NoBookingRepo {
	return &NoBookingRepo{db: db}
}

// FindNoBooking devuelve las conversaciones con una entrada al flujo de agendar en [from, to) que no
// tienen cita, o cuya última cita dejó procedimientos pendientes, ordenadas por última actividad. Si
// hay más de limit, devuelve las primeras limit y true. Pocas consultas por rango, por lotes de ids.
func (r *NoBookingRepo) FindNoBooking(ctx context.Context, from, to time.Time, limit int) ([]NoBookingSession, bool, error) {
	byID, order, err := r.entries(ctx, from, to)
	if err != nil || len(order) == 0 {
		return nil, false, err
	}
	if err := r.fillSessions(ctx, byID, order); err != nil {
		return nil, false, err
	}
	booked, err := r.fillBookings(ctx, byID, order)
	if err != nil {
		return nil, false, err
	}
	var out []*NoBookingSession
	for _, id := range order {
		s := byID[id]
		if s.StartedAt.IsZero() { // la fila de sessions ya no existe
			continue
		}
		if booked[id] && !s.PendingAfterBooking {
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastActivityAt.Before(out[j].LastActivityAt) })
	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	if len(out) == 0 {
		return nil, false, nil
	}
	kept := make(map[string]*NoBookingSession, len(out))
	ids := make([]string, 0, len(out))
	for _, s := range out {
		kept[s.SessionID] = s
		ids = append(ids, s.SessionID)
	}
	for _, fill := range []func(context.Context, map[string]*NoBookingSession, []string) error{
		r.fillBookedLater, r.fillLastEvents, r.fillFlowEvents, r.fillContext, r.fillEscalations,
	} {
		if err := fill(ctx, kept, ids); err != nil {
			return nil, false, err
		}
	}
	res := make([]NoBookingSession, len(out))
	for i, s := range out {
		res[i] = *s
	}
	return res, truncated, nil
}

// entries lee las entradas del rango y se queda con la primera de cada sesión.
func (r *NoBookingRepo) entries(ctx context.Context, from, to time.Time) (map[string]*NoBookingSession, []string, error) {
	types := make([]string, 0, len(noBookingEntryTypes))
	for t := range noBookingEntryTypes {
		types = append(types, t)
	}
	slices.Sort(types)
	args := []interface{}{from, to}
	for _, t := range types {
		args = append(args, t)
	}
	//nolint:gosec // G202: `placeholders` es una tira de "?" generada de len(types); los valores viajan como parámetros.
	rows, err := r.db.QueryContext(ctx,
		`SELECT session_id, event_type, COALESCE(event_data, ''), created_at FROM chat_events
		 WHERE created_at >= ? AND created_at < ? AND session_id IS NOT NULL AND session_id <> ''
		   AND event_type IN (`+placeholders(len(types))+`)
		 ORDER BY created_at ASC, id ASC`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("no-booking entries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	byID := map[string]*NoBookingSession{}
	var order []string
	for rows.Next() {
		var id, typ, data string
		var at time.Time
		if err := rows.Scan(&id, &typ, &data, &at); err != nil {
			return nil, nil, fmt.Errorf("scan no-booking entry: %w", err)
		}
		if _, seen := byID[id]; seen {
			continue
		}
		if entry := entryFromEvent(typ, decodeEventData(data)); entry != "" {
			byID[id] = &NoBookingSession{SessionID: id, Entry: entry, EntryAt: at}
			order = append(order, id)
		}
	}
	return byID, order, rows.Err()
}

func (r *NoBookingRepo) fillSessions(ctx context.Context, byID map[string]*NoBookingSession, ids []string) error {
	return r.eachBatch(ctx, ids,
		`SELECT id, phone_number, COALESCE(status,''), current_state, retry_count, created_at, last_activity_at,
		        COALESCE(patient_name,'')
		 FROM sessions WHERE id IN (%s)`, nil,
		func(rows *sql.Rows) error {
			var id string
			var s NoBookingSession
			var name string
			if err := rows.Scan(&id, &s.Phone, &s.Status, &s.FinalState, &s.RetryCount, &s.StartedAt, &s.LastActivityAt, &name); err != nil {
				return err
			}
			if name != "" {
				s.NameWords = append(s.NameWords, strings.Fields(name)...)
			}
			if t := byID[id]; t != nil {
				t.Phone, t.Status, t.FinalState, t.RetryCount = s.Phone, s.Status, s.FinalState, s.RetryCount
				t.StartedAt, t.LastActivityAt = s.StartedAt, s.LastActivityAt
				t.NameWords = append(t.NameWords, s.NameWords...)
			}
			return nil
		})
}

// fillBookings marca qué sesiones tienen cita y si la última dejó procedimientos pendientes.
func (r *NoBookingRepo) fillBookings(ctx context.Context, byID map[string]*NoBookingSession, ids []string) (map[string]bool, error) {
	booked := map[string]bool{}
	err := r.eachBatch(ctx, ids,
		`SELECT session_id, event_type, COALESCE(event_data, '') FROM chat_events
		 WHERE session_id IN (%s) AND event_type IN ('booking_success','waiting_list_booking_success')
		 ORDER BY created_at ASC, id ASC`, nil,
		func(rows *sql.Rows) error {
			var id, typ, data string
			if err := rows.Scan(&id, &typ, &data); err != nil {
				return err
			}
			s := byID[id]
			if s == nil {
				return nil
			}
			booked[id] = true
			d := decodeEventData(data)
			next, _ := d["next_procedure"].(bool)
			s.PendingAfterBooking = typ == "booking_success" && next
			if code, _ := d["cups_code"].(string); typ == "booking_success" && code != "" {
				s.BookedCups = append(s.BookedCups, code)
			}
			return nil
		})
	return booked, err
}

// fillBookedLater: el mismo contacto agendó en OTRA sesión el mismo día de la entrada, después de ella.
// Compara por phone_number: otra conversación de Néctar del mismo paciente no se reconoce.
func (r *NoBookingRepo) fillBookedLater(ctx context.Context, kept map[string]*NoBookingSession, ids []string) error {
	byPhone := map[string][]*NoBookingSession{}
	var phones []string
	minAt, maxAt := time.Time{}, time.Time{}
	for _, id := range ids {
		s := kept[id]
		if _, ok := byPhone[s.Phone]; !ok {
			phones = append(phones, s.Phone)
		}
		byPhone[s.Phone] = append(byPhone[s.Phone], s)
		if minAt.IsZero() || s.EntryAt.Before(minAt) {
			minAt = s.EntryAt
		}
		if s.EntryAt.After(maxAt) {
			maxAt = s.EntryAt
		}
	}
	y, m, d := maxAt.Date()
	end := time.Date(y, m, d, 0, 0, 0, 0, maxAt.Location()).AddDate(0, 0, 1)
	return r.eachBatch(ctx, phones,
		`SELECT phone_number, session_id, created_at FROM chat_events
		 WHERE phone_number IN (%s) AND event_type IN ('booking_success','waiting_list_booking_success')
		   AND created_at >= ? AND created_at < ?`, []interface{}{minAt, end},
		func(rows *sql.Rows) error {
			var phone string
			var sid sql.NullString
			var at time.Time
			if err := rows.Scan(&phone, &sid, &at); err != nil {
				return err
			}
			for _, s := range byPhone[phone] {
				if sid.String != s.SessionID && at.After(s.EntryAt) && sameDay(at, s.EntryAt) {
					s.BookedLaterSameDay = true
				}
			}
			return nil
		})
}

func (r *NoBookingRepo) fillLastEvents(ctx context.Context, kept map[string]*NoBookingSession, ids []string) error {
	return r.eachBatch(ctx, ids,
		`SELECT id, session_id, event_type, data, created_at FROM (
		   SELECT id, session_id, event_type, COALESCE(event_data, '') AS data, created_at,
		          ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY created_at DESC, id DESC) AS rn
		   FROM chat_events WHERE session_id IN (%s)) t
		 WHERE rn <= `+fmt.Sprint(noBookingLastEvents)+` ORDER BY session_id, created_at ASC, id ASC`, nil,
		func(rows *sql.Rows) error {
			var e ChatEvent
			var data string
			if err := rows.Scan(&e.ID, &e.SessionID, &e.EventType, &data, &e.CreatedAt); err != nil {
				return err
			}
			if s := kept[e.SessionID]; s != nil {
				e.EventData = decodeEventData(data)
				s.LastEvents = append(s.LastEvents, e)
			}
			return nil
		})
}

func (r *NoBookingRepo) fillFlowEvents(ctx context.Context, kept map[string]*NoBookingSession, ids []string) error {
	traces := make([]string, len(ids))
	for i, id := range ids {
		traces[i] = "sess:" + id
	}
	flowArgs := make([]interface{}, len(noBookingFlows))
	for i, f := range noBookingFlows {
		flowArgs[i] = f
	}
	err := r.eachBatch(ctx, traces,
		`SELECT trace_id, flow, step, level, outcome, COALESCE(reason, ''), created_at FROM flow_events
		 WHERE trace_id IN (%s) AND flow IN (`+placeholders(len(noBookingFlows))+`)
		 ORDER BY created_at ASC, id ASC`, flowArgs,
		func(rows *sql.Rows) error {
			var e domain.FlowEvent
			if err := rows.Scan(&e.TraceID, &e.Flow, &e.Step, &e.Level, &e.Outcome, &e.Reason, &e.CreatedAt); err != nil {
				return err
			}
			if s := kept[strings.TrimPrefix(e.TraceID, "sess:")]; s != nil {
				s.FlowEvents = append(s.FlowEvents, e)
			}
			return nil
		})
	for _, s := range kept {
		if n := len(s.FlowEvents); n > noBookingFlowEvents {
			s.FlowEvents = s.FlowEvents[n-noBookingFlowEvents:]
		}
	}
	return err
}

func (r *NoBookingRepo) fillContext(ctx context.Context, kept map[string]*NoBookingSession, ids []string) error {
	return r.eachBatch(ctx, ids,
		`SELECT session_id, ctx_key, ctx_value FROM session_context
		 WHERE session_id IN (%s) AND ctx_key IN ('last_bot_msg', 'ocr_cups_json', 'patient_name',
		       'reg_first_name', 'reg_second_name', 'reg_first_surname', 'reg_second_surname')`, nil,
		func(rows *sql.Rows) error {
			var id, key, val string
			if err := rows.Scan(&id, &key, &val); err != nil {
				return err
			}
			if s := kept[id]; s != nil {
				switch key {
				case "last_bot_msg":
					s.LastBotMsg = val
				case "ocr_cups_json":
					s.OrderCups = orderCupsCodes(val)
				default: // nombre del paciente o del registro
					s.NameWords = append(s.NameWords, strings.Fields(val)...)
				}
			}
			return nil
		})
}

func (r *NoBookingRepo) fillEscalations(ctx context.Context, kept map[string]*NoBookingSession, ids []string) error {
	return r.eachBatch(ctx, ids,
		`SELECT session_id, escalated_at, COALESCE(from_state,''), COALESCE(escalation_reason,''), COALESCE(team_id,''),
		        COALESCE(agent_name,''), first_agent_msg_at, resumed_at, COALESCE(outcome,''), COALESCE(nectar_line,'')
		 FROM escalations WHERE session_id IN (%s) ORDER BY escalated_at ASC, id ASC`, nil,
		func(rows *sql.Rows) error {
			var id string
			var e EscalationRecord
			var first, resumed sql.NullTime
			if err := rows.Scan(&id, &e.EscalatedAt, &e.FromState, &e.Reason, &e.TeamID, &e.AgentName,
				&first, &resumed, &e.Outcome, &e.NectarLine); err != nil {
				return err
			}
			if first.Valid {
				t := first.Time
				e.FirstAgentMsgAt = &t
			}
			if resumed.Valid {
				t := resumed.Time
				e.ResumedAt = &t
			}
			if s := kept[id]; s != nil {
				s.Escalations = append(s.Escalations, e)
			}
			return nil
		})
}

// eachBatch corre query (con un %s para la lista IN) por lotes de noBookingBatch valores; extra va
// después de la lista. scan procesa cada fila.
func (r *NoBookingRepo) eachBatch(ctx context.Context, values []string, query string, extra []interface{},
	scan func(*sql.Rows) error,
) error {
	for start := 0; start < len(values); start += noBookingBatch {
		batch := values[start:min(start+noBookingBatch, len(values))]
		args := make([]interface{}, 0, len(batch)+len(extra))
		for _, v := range batch {
			args = append(args, v)
		}
		args = append(args, extra...)
		if err := r.queryEach(ctx, fmt.Sprintf(query, placeholders(len(batch))), args, scan); err != nil {
			return err
		}
	}
	return nil
}

func (r *NoBookingRepo) queryEach(ctx context.Context, query string, args []interface{}, scan func(*sql.Rows) error) error {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("no-booking query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("no-booking scan: %w", err)
		}
	}
	return rows.Err()
}

// decodeEventData lee el JSON de event_data; vacío o roto → nil.
func decodeEventData(raw string) map[string]interface{} {
	if raw == "" {
		return nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.In(a.Location()).Date()
	return ay == by && am == bm && ad == bd
}
