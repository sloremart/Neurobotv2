package domain

import "time"

// VideoDurations son las duraciones en horas de una videotelemetría con código propio en SIESA
// (891901-4 … 891901-72).
var VideoDurations = map[int]bool{4: true, 6: true, 12: true, 24: true, 48: true, 72: true}

// VideoBooking es una cita de videotelemetría no cancelada: ocupa un equipo desde su día y tantos días más
// como días completos dure.
type VideoBooking struct {
	AppointmentID string
	Date          time.Time
	Hours         int
}
