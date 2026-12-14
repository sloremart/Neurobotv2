package services

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
)

type captureConfirmLog struct{ entries []domain.ConfirmationEntry }

func (c *captureConfirmLog) InsertBatch(_ context.Context, e []domain.ConfirmationEntry) error {
	c.entries = append(c.entries, e...)
	return nil
}

// T4 de las plantillas (2026-11-30): confirmation_log.channel es enum('whatsapp','ivr','voz') y la
// confirmación por aviso y por el flujo pasan «whatsapp_bot»: MySQL rechazaba la fila («Data
// truncated for column 'channel'») y esas confirmaciones nunca quedaban en el log.
func TestConfirmBlock_LogChannelFitsTheEnum(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"whatsapp_bot", "whatsapp"},
		{"whatsapp", "whatsapp"},
		{"ivr", "ivr"},
		{"voz", "voz"},
	} {
		svc := NewAppointmentService(&mockAppointmentRepo{}, &config.Config{})
		log := &captureConfirmLog{}
		svc.SetConfirmationLog(log)
		if err := svc.ConfirmBlock(context.Background(), []domain.Appointment{{ID: "1", PatientID: "P"}}, tc.in, "c"); err != nil {
			t.Fatal(err)
		}
		if len(log.entries) != 1 || log.entries[0].Channel != tc.want {
			t.Errorf("%s: canal en el log %+v, quiero %q", tc.in, log.entries, tc.want)
		}
	}
}
