// Package domain define los tipos de dominio (entidades del negocio) compartidos por el bot.
package domain

import "time"

// Tipos de KPI de SIESA expuestos (solo lectura, agregados) al dashboard. Las consultas que los
// producen usan WITH (NOLOCK), agregan en el servidor (GROUP BY) y se acotan por fecha, de modo
// que devuelven decenas de filas (no miles) y no bloquean la UI de SIESA. Ver siesa.AnalyticsRepo.

// OccupancyRow es la ocupación de la agenda de un médico en un día: slots ocupados vs libres.
type OccupancyRow struct {
	Medico   int    `json:"medico"` // sis_medi.codigo
	Nombre   string `json:"nombre"`
	Fecha    string `json:"fecha"` // YYYY-MM-DD
	Ocupados int    `json:"ocupados"`
	Libres   int    `json:"libres"`
}

// AppointmentStateRow es el conteo de citas por día y SITUACIÓN, usando la definición de SIESA que
// dedujimos (ver siesa.AppointmentRepo): cancelada = estado 'C'; confirmada = AsistenciaConfirmada=1
// o estado 'CC'; atendida = estado 'A'; pendiente = el resto. NO es el estado crudo (CC no es
// cancelada; la confirmación vive en AsistenciaConfirmada, no solo en el estado).
type AppointmentStateRow struct {
	Fecha     string `json:"fecha"`     // YYYY-MM-DD
	Situacion string `json:"situacion"` // pendiente | confirmada | atendida | cancelada
	Total     int    `json:"total"`
}

// NoShowRow es el KPI de inasistencia (no-show) REAL por día, calculado solo sobre las citas
// PASADAS (fecha < hoy). De las citas que debían atenderse (esperadas = no canceladas), cuántas se
// atendieron (estado 'A') y cuántas quedaron sin finalizar (no-show: ni canceladas ni atendidas).
// Las citas pendientes/confirmadas FUTURAS no cuentan: aún no han ocurrido, no son inasistencia.
type NoShowRow struct {
	Fecha     string `json:"fecha"`      // YYYY-MM-DD
	Esperadas int    `json:"esperadas"`  // citas pasadas no canceladas (= atendidas + sin_cerrar + no_show)
	Atendidas int    `json:"atendidas"`  // estado 'A'
	SinCerrar int    `json:"sin_cerrar"` // confirmada (AsistenciaConfirmada=1 o estado='CC') pero no cerrada — pudo asistir
	NoShow    int    `json:"no_show"`    // no-show PURO: pasada, no cancelada, no atendida y NO confirmada
}

// NoShowLeadRow agrupa el no-show por ANTELACION (dias entre solicitud y cita). Hallazgo 8.1 #2:
// el bucket 0-1d concentraba 25,6% de no-show (56% del total) por quedar fuera del recordatorio
// de las 07:00 - este KPI vigila que el recordatorio de corta antelacion lo haga caer.
type NoShowLeadRow struct {
	Bucket    string `json:"bucket"` // 0-1d | 2-3d | 4-7d | 8-15d | >15d
	Esperadas int    `json:"esperadas"`
	NoShow    int    `json:"no_show"`
}

// BotCreatedRow es el conteo de citas REALES creadas por el bot en SIESA por día (por
// cod_user_asigna_cita = cédula del bot, sobre fecha_solicitud). Es la verdad de negocio que se cruza
// con las sesiones del bot para medir la conversión real (no el evento appointment_created, que es
// solo lo que el bot creyó hacer).
type BotCreatedRow struct {
	Fecha string `json:"fecha"` // YYYY-MM-DD (fecha_solicitud)
	Total int    `json:"total"`
}

// BotAppointmentCup es una cita creada por el bot con su CUPS y médico. Se cruza con cups_medico
// (catálogo local) para detectar médico mal asignado (conciliación bot↔SIESA).
type BotAppointmentCup struct {
	CitaID  int    `json:"cita_id"`
	CodMedi int    `json:"cod_medi"`
	Cups    string `json:"cups"`
	Fecha   string `json:"fecha"` // YYYY-MM-DD (fecha de la cita)
}

// SlotRecoveryDay es el agregado por día (fecha de la CITA) del KPI "recuperación de cupos
// cancelados": cuántos slots con cita quedaron cancelados ese día y cuántos de esos se volvieron
// a ocupar con una cita nueva (mismo médico+fecha+hora, creada después).
type SlotRecoveryDay struct {
	Dia        string `json:"dia"` // YYYY-MM-DD (fecha de la cita/slot)
	Canceladas int    `json:"canceladas"`
	Rellenadas int    `json:"rellenadas"`
}

// SlotRecoveryData es el resultado SIESA del KPI: la serie por día y los IDs de las citas que
// RE-OCUPARON un slot cancelado — el caller los cruza con la BD local para saber cuáles nacieron
// de la lista de espera (waiting_list.appointment_id / flow_events lista_espera/booked).
type SlotRecoveryData struct {
	PorDia        []SlotRecoveryDay `json:"por_dia"`
	RefillCitaIDs []string          `json:"-"`
}

// OpportunityAsuntoRow es una celda del histograma de oportunidad de cita por asunto: cuántas citas
// (no canceladas, solicitadas en el rango) tuvieron Days días de espera, separadas por si las creó el bot.
type OpportunityAsuntoRow struct {
	Asunto int  `json:"asunto"`
	Bot    bool `json:"bot"`
	Days   int  `json:"dias"`
	Count  int  `json:"citas"`
}

// OpportunityContractRow es la misma celda por contrato (entidad); Consult dice si son consultas
// (asuntos 1, 7, 8, 9, 10, 11 y las teleconsultas 21 y 22), que el dashboard compara con otra meta.
type OpportunityContractRow struct {
	Contract string `json:"contrato"`
	Name     string `json:"nombre"`
	Consult  bool   `json:"consulta"`
	Bot      bool   `json:"bot"`
	Days     int    `json:"dias"`
	Count    int    `json:"citas"`
}

// OpportunityData son los dos histogramas de oportunidad de cita (sin PII): el dashboard calcula de
// ellos promedio, mediana y % dentro de la meta.
type OpportunityData struct {
	ByAsunto   []OpportunityAsuntoRow   `json:"by_asunto"`
	ByContract []OpportunityContractRow `json:"by_contrato"`
}

// SleepStudyCount es una celda de la lectura de control de las citas de sueño y EEG (médicos 24 y 25),
// sin datos de paciente: cuántas citas no canceladas hubo por CUPS, día de la semana (0 = domingo) y hora
// de la cita, con el tipo de servicio, primera vez/control y cantidad que SIESA les puso, separando las
// del bot.
type SleepStudyCount struct {
	Cups              string `json:"cups"`
	Weekday           int    `json:"dia_semana"`
	Hour              int    `json:"hora"`
	TipoServicio      int    `json:"tipo_servicio"`
	PrimeraVezControl int    `json:"primera_vez_control"`
	Cantidad          int    `json:"cantidad"`
	ByBot             bool   `json:"bot"`
	Citas             int    `json:"citas"`
}

// CitaValue es una cita del período del panel de dirección (uso interno del bot: el endpoint solo
// publica agregados). Attended = estado 'A'; las no atendidas son pendientes (fecha ≥ hoy, no canceladas).
// Value es el valor a tarifa (0 y Priced=false si no se encontró tarifa > 0).
type CitaValue struct {
	CitaID      string
	Asunto      int
	Bot         bool
	Attended    bool
	Value       float64
	Priced      bool
	RequestedAt time.Time // fecha_solicitud, hora local
}

// OccupiedAsuntoRow son los cupos ocupados del período por asunto de la cita, y cuántos son del bot.
type OccupiedAsuntoRow struct {
	Asunto      int `json:"asunto"`
	Occupied    int `json:"ocupados"`
	OccupiedBot int `json:"ocupados_bot"`
}

// FreeAgendaRow son los cupos libres del período de las agendas con esa lista (ordenada) de asuntos.
type FreeAgendaRow struct {
	Asuntos []int `json:"asuntos"`
	Free    int   `json:"libres"`
}

// PeriodOccupancy es la ocupación de la agenda en el período del panel de dirección.
type PeriodOccupancy struct {
	Occupied []OccupiedAsuntoRow
	Free     []FreeAgendaRow
}

// CitaOutcome es una cita del período de las vistas de detalle con su resultado (definición de
// NoShowByDay): uso interno del bot, el endpoint solo publica agregados.
type CitaOutcome struct {
	CitaID       string
	Contract     string
	ContractName string
	PatientID    string // autoid
	Date         string // YYYY-MM-DD
	Asunto       int
	Bot          bool
	Cancelled    bool // estado C
	Past         bool // fecha < hoy
	Attended     bool // estado A
	Unclosed     bool // confirmada (AsistenciaConfirmada=1 o estado CC) pero no finalizada
}

// PatientDate es el paciente y la fecha de una cita (clave del cruce con los recordatorios).
type PatientDate struct {
	PatientID string
	Date      string
}

// ReminderRecord es un aviso de confirmación del historial: la cita guardada, su estado final y si el
// aviso no alcanzó a salir (unsent). Uso interno de las vistas de detalle.
type ReminderRecord struct {
	CitaID string
	Status string
	Unsent bool
}
