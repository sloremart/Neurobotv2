package handlers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// videoCapacity dice si un día ya tiene todos los equipos de videotelemetría ocupados (services.SlotService).
type videoCapacity interface {
	VideoDayFull(ctx context.Context, day time.Time, excludeApptID string) (bool, error)
}

// videoBookingLock deja grabar un video a la vez en todo el proceso: entre contar los equipos y grabar no se
// cuela otra sesión. Es un canal y no un mutex para poder dejar de esperar con el plazo del turno.
var videoBookingLock = make(chan struct{}, 1)

// videoLockWait es lo más que un paciente espera a que termine otra grabación: deja plazo del turno para volver
// a buscar horarios.
const videoLockWait = 20 * time.Second

// errVideoCapacity: no se pudo saber si queda equipo; el video no se graba y va al asesor.
var errVideoCapacity = errors.New("no se pudo contar los equipos de video")

// bookVideo graba un video con create solo si ese día queda un equipo, contado otra vez y con el candado
// tomado. Va fuera de la transacción de la cita: dentro podría interbloquear con SIESA. Lleno, o sin turno
// para grabar dentro del plazo, es domain.ErrSlotTaken: el paciente vuelve a buscar.
func bookVideo(ctx context.Context, capacity videoCapacity, day time.Time, excludeApptID string, create func() (string, error)) (string, error) {
	if capacity == nil || day.IsZero() {
		return "", errVideoCapacity
	}
	wait := time.NewTimer(videoLockWait)
	defer wait.Stop()
	select {
	case videoBookingLock <- struct{}{}:
	case <-wait.C:
		return "", domain.ErrSlotTaken
	case <-ctx.Done():
		return "", domain.ErrSlotTaken
	}
	defer func() { <-videoBookingLock }()
	full, err := capacity.VideoDayFull(ctx, day, excludeApptID)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errVideoCapacity, err)
	}
	if full {
		return "", domain.ErrSlotTaken
	}
	return create()
}
