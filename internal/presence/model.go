// Package presence define los tipos de la captura de presencia de asesores (Néctar y Bird):
// el estado normalizado, la lectura de un asesor y el almacén donde se guardan los cambios.
package presence

import (
	"context"
	"strings"
	"time"
)

// Platform es la plataforma de mensajería de donde sale la lectura.
type Platform string

const (
	// Nectar es la plataforma Néctar.
	Nectar Platform = "nectar"
	// Bird es la plataforma Bird.
	Bird Platform = "bird"
)

// Status es el estado normalizado de un asesor, igual para las dos plataformas.
type Status string

const (
	// StatusAvailable indica que puede recibir conversaciones.
	StatusAvailable Status = "available"
	// StatusBusy indica en una llamada u ocupado.
	StatusBusy Status = "busy"
	// StatusAway indica conectado pero ausente o sin señal.
	StatusAway Status = "away"
	// StatusOffline indica desconectado.
	StatusOffline Status = "offline"
	// StatusUnknown indica que el valor de la plataforma no se pudo interpretar.
	StatusUnknown Status = "unknown"
)

// Reading es la lectura de un asesor en un instante. Raw es el valor crudo de la plataforma
// (siempre se guarda, para poder reinterpretarlo); PlatformChangedAt es la hora del último
// cambio según la plataforma, si la informa.
type Reading struct {
	AgentID           string
	Name              string
	Email             string
	Active            bool
	Status            Status
	Raw               string
	PlatformChangedAt *time.Time
}

// Store es el almacén de la presencia.
type Store interface {
	// LastStatuses devuelve el último estado guardado de cada asesor de la plataforma.
	LastStatuses(ctx context.Context, p Platform) (map[string]Status, error)
	// SaveChanges inserta una fila por lectura, vistas en at.
	SaveChanges(ctx context.Context, p Platform, at time.Time, rs []Reading) error
	// Heartbeat devuelve la última lectura buena de la plataforma, o nil si nunca hubo.
	Heartbeat(ctx context.Context, p Platform) (*time.Time, error)
	SetHeartbeat(ctx context.Context, p Platform, at time.Time) error
	// SaveGap registra un tramo sin lectura.
	SaveGap(ctx context.Context, p Platform, from, to time.Time) error
	// SaveBirdAgents hace upsert del directorio de Bird. Quien ya no viene queda inactivo y
	// conserva su inactive_since (la primera vez se fija en at); si vuelve, queda activo.
	SaveBirdAgents(ctx context.Context, at time.Time, rs []Reading) error
	// SaveShiftWindows guarda las ventanas del día y el canal solo si cambiaron; dice si escribió.
	SaveShiftWindows(ctx context.Context, day time.Time, channel string, windows [][2]string, at time.Time) (changed bool, err error)
	// Purge borra cambios y huecos anteriores a before.
	Purge(ctx context.Context, before time.Time) error
}

// NormalizeEmail pasa el correo a minúsculas y le quita todo espacio.
func NormalizeEmail(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), ""))
}

// NectarStatus traduce la presencia de Néctar. La columna no dice si el asesor puede recibir
// (una pestaña congelada sigue available): canReceive false baja available a away.
func NectarStatus(presence string, canReceive *bool) Status {
	switch strings.ToLower(strings.TrimSpace(presence)) {
	case "available", "online":
		if canReceive != nil && !*canReceive {
			return StatusAway
		}
		return StatusAvailable
	case "busy":
		return StatusBusy
	case "away":
		return StatusAway
	case "offline":
		return StatusOffline
	}
	return StatusUnknown
}

// NectarRaw es la presencia tal cual, más "/sin_senal" cuando canReceive es false.
func NectarRaw(presence string, canReceive *bool) string {
	if canReceive != nil && !*canReceive {
		return presence + "/sin_senal"
	}
	return presence
}

// BirdStatus traduce el estado de Bird. La actividad manda cuando viene: available es disponible,
// in-call es ocupado, y cualquier otra (p. ej. not-available) es que no recibe llamadas, así que el
// estado del asesor solo decide entre offline (offline, inactive) y away (cualquier otro, incluido
// active). Solo con la actividad vacía se usa la tabla del estado: active = disponible, away y
// out-of-office = away, offline e inactive = offline; lo demás, unknown.
func BirdStatus(status, activity string) Status {
	st := strings.ToLower(strings.TrimSpace(status))
	switch act := strings.ToLower(strings.TrimSpace(activity)); act {
	case "":
		// Sin actividad: manda el estado.
	case "available":
		return StatusAvailable
	case "in-call":
		return StatusBusy
	default:
		if st == "offline" || st == "inactive" {
			return StatusOffline
		}
		return StatusAway
	}
	switch st {
	case "away", "out-of-office":
		return StatusAway
	case "offline", "inactive":
		return StatusOffline
	case "active":
		return StatusAvailable
	}
	return StatusUnknown
}
