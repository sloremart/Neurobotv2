package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

func pageSlots(day string, n int) []services.AvailableSlot {
	slots := make([]services.AvailableSlot, n)
	for i := range slots {
		slots[i] = services.AvailableSlot{
			TimeSlot: fmt.Sprintf("%s10%02d", day, i), Date: day, DoctorSiesaCode: "20", AgendaID: 7,
		}
	}
	return slots
}

func keysOf(slots []services.AvailableSlot) []string {
	keys := make([]string, len(slots))
	for i := range slots {
		keys[i] = slotKey(&slots[i])
	}
	return keys
}

// Migración 052: «Ninguno me sirve» → «Sí, avisarme» guarda en la entrada los horarios que el
// paciente vio (la página actual y las anteriores de «Ver más»), para que el aviso solo salga por
// OTRO horario.
func TestNoneFitWaitingList_StoresShownSlotsAsExcluded(t *testing.T) {
	page1 := pageSlots("20261201", 5)
	page2 := pageSlots("20261202", 3)

	// «Ver más» desde la primera página guarda sus claves.
	m := sm.NewMachine()
	m.Register(sm.StateShowSlots, showSlotsHandler(nil))
	sess := testSess(sm.StateShowSlots)
	sess.Context["available_slots_json"] = slotsJSON(page1)
	sess.Context["slots_seen_keys"] = `["viejo|de|otra_busqueda"]` // primera página: no cuenta
	res, err := m.Process(context.Background(), sess, textM("6"))
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	if err := json.Unmarshal([]byte(res.UpdateCtx["slots_seen_keys"]), &seen); err != nil || !slices.Equal(seen, keysOf(page1)) {
		t.Fatalf("slots_seen_keys = %q (%v), want las 5 de la página 1", res.UpdateCtx["slots_seen_keys"], err)
	}

	// Segunda página, «Ninguno me sirve» y «Sí, avisarme».
	var created *domain.WaitingListEntry
	repo := &testutil.MockWaitingListCreator{CreateFn: func(_ context.Context, e *domain.WaitingListEntry) error {
		created = e
		return nil
	}}
	sess = testSess(sm.StateOfferWaitingList)
	sess.Context["patient_id"] = "PAT001"
	sess.Context["cups_code"] = "890274"
	sess.Context["cups_name"] = "CONSULTA"
	sess.Context["available_slots_json"] = slotsJSON(page2)
	sess.Context["slots_after_date"] = "2026-12-01"
	sess.Context["slots_seen_keys"] = res.UpdateCtx["slots_seen_keys"]
	sess.Context["wl_offer_reason"] = "none_fit"
	if _, err := offerWaitingListHandler(repo)(context.Background(), sess, postbackM("wl_yes")); err != nil {
		t.Fatal(err)
	}
	want := append(keysOf(page1), keysOf(page2)...)
	if created == nil || !slices.Equal(created.ExcludedSlots, want) {
		t.Fatalf("ExcludedSlots = %v, want %v", created, want)
	}

	// Inscripción sin horarios (no none_fit): sin exclusiones, como siempre.
	created = nil
	delete(sess.Context, "wl_offer_reason")
	if _, err := offerWaitingListHandler(repo)(context.Background(), sess, postbackM("wl_yes")); err != nil {
		t.Fatal(err)
	}
	if created == nil || len(created.ExcludedSlots) != 0 {
		t.Fatalf("sin none_fit: ExcludedSlots = %v, want vacío", created)
	}
}

// «Ninguno me sirve» durante una reprogramación propia (reschedule_appt_id, sin skip_cancel): la
// cita original sigue vigente, así que sale el mismo fallback que noSlotsHandler, sin lista de
// espera. Con skip_cancel=1 (cancelación de la clínica) sigue ofreciendo la lista de espera.
func TestShowSlots_NoneFitDuringReschedule_UsesRescheduleFallback(t *testing.T) {
	for _, tc := range []struct {
		skipCancel string
		want       string
	}{{"", sm.StateNotifRescheduleFallback}, {"0", sm.StateNotifRescheduleFallback}, {"1", sm.StateOfferWaitingList}} {
		m := sm.NewMachine()
		m.Register(sm.StateShowSlots, showSlotsHandler(nil))
		sess := testSess(sm.StateShowSlots)
		sess.Context["available_slots_json"] = slotsJSON(nSlots(3))
		sess.Context["cups_name"] = "RESONANCIA"
		sess.Context["reschedule_appt_id"] = "9876"
		if tc.skipCancel != "" {
			sess.Context["reschedule_skip_cancel"] = tc.skipCancel
		}
		res, err := m.Process(context.Background(), sess, textM("4"))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != tc.want {
			t.Fatalf("skip_cancel=%q: next=%s, want %s", tc.skipCancel, res.NextState, tc.want)
		}
		if tc.want != sm.StateNotifRescheduleFallback {
			continue
		}
		bm, ok := res.Messages[0].(*sm.ButtonMessage)
		want := rescheduleFallbackButtons()
		if !ok || bm.Text != rescheduleFallbackQuestion("RESONANCIA") || len(bm.Buttons) != len(want) {
			t.Fatalf("skip_cancel=%q: %+v", tc.skipCancel, res.Messages)
		}
		for i := range want {
			if bm.Buttons[i] != want[i] {
				t.Errorf("botón %d = %+v, want %+v", i, bm.Buttons[i], want[i])
			}
		}
		if _, set := res.UpdateCtx["wl_offer_reason"]; set {
			t.Error("no debe quedar oferta de lista de espera")
		}
	}
}
