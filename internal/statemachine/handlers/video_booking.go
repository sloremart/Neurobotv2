package handlers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// videoCapacity dice si un día ya no recibe otro video de la duración de ese código (services.SlotService).
type videoCapacity interface {
	VideoDayFull(ctx context.Context, code string, day time.Time, excludeApptID string) (bool, error)
}

// sleepCapacity dice si una noche ya no recibe a otro paciente de ese estudio de sueño (services.SlotService).
type sleepCapacity interface {
	SleepNightFull(ctx context.Context, code string, night time.Time, excludeApptID string) (bool, error)
}

// videoBookingLock deja grabar un video o una noche de sueño a la vez en todo el proceso: entre contar los lugares y
// grabar no se cuela otra sesión. Uno solo para los dos, porque un video también ocupa una cama. Es un canal y no un
// mutex para poder dejar de esperar con el plazo del turno.
var videoBookingLock = make(chan struct{}, 1)

// videoLockWait es lo más que un paciente espera a que termine otra grabación: deja plazo del turno para volver
// a buscar horarios.
const videoLockWait = 20 * time.Second

// errCapacityUnknown: no se pudo saber si queda lugar; el estudio no se graba y va al asesor.
var errCapacityUnknown = errors.New("no se pudo contar los lugares del estudio")

// bookVideo graba un video con create solo si ese día queda un equipo y, si es de 24 horas, también al día
// siguiente y una cama esa noche.
func bookVideo(ctx context.Context, capacity videoCapacity, code string, day time.Time, excludeApptID string, create func() (string, error)) (string, error) {
	if capacity == nil || day.IsZero() {
		return "", errCapacityUnknown
	}
	return bookIfFree(ctx, func() (bool, error) { return capacity.VideoDayFull(ctx, code, day, excludeApptID) }, create)
}

// bookSleep graba un estudio de sueño con create solo si esa noche queda cama (y equipo, si es de CPAP).
func bookSleep(ctx context.Context, capacity sleepCapacity, code string, night time.Time, excludeApptID string, create func() (string, error)) (string, error) {
	if capacity == nil || night.IsZero() {
		return "", errCapacityUnknown
	}
	return bookIfFree(ctx, func() (bool, error) { return capacity.SleepNightFull(ctx, code, night, excludeApptID) }, create)
}

// bookIfFree graba con create solo si full dice que queda lugar, contado otra vez y con el candado tomado. Va fuera
// de la transacción de la cita: dentro podría interbloquear con SIESA. Lleno, o sin turno para grabar dentro del
// plazo, es domain.ErrSlotTaken: el paciente vuelve a buscar.
func bookIfFree(ctx context.Context, full func() (bool, error), create func() (string, error)) (string, error) {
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
	isFull, err := full()
	if err != nil {
		return "", fmt.Errorf("%w: %w", errCapacityUnknown, err)
	}
	if isFull {
		return "", domain.ErrSlotTaken
	}
	return create()
}
