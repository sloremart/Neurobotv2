package domain

import "time"

// VideoDurations son las duraciones en horas de una videotelemetría con código propio en SIESA
// (891901-4 … 891901-72).
var VideoDurations = map[int]bool{4: true, 6: true, 12: true, 24: true, 48: true, 72: true}

// VideoBooking es una cita de videotelemetría no cancelada: ocupa un equipo desde su día y tantos días más
// como días completos dure. Start es su fecha y hora de inicio, para saber si pasa la noche en una cama.
type VideoBooking struct {
	AppointmentID string
	Date          time.Time
	Start         time.Time
	Hours         int
}

// VideoUnknownStartHour es la hora que se supone a un video sin hora legible: las 17:00, que cuentan como noche.
const VideoUnknownStartHour = 17

// SleepBooking es una cita no cancelada del médico de las camas: ocupa una cama su noche y, si es una titulación
// de CPAP, también un equipo.
type SleepBooking struct {
	AppointmentID string
	Date          time.Time
	CPAP          bool
}
