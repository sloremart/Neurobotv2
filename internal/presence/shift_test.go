package presence

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// between devuelve un horario abierto en [from, to) horas del día.
func between(ranges ...[2]int) func(time.Time) bool {
	return func(t time.Time) bool {
		for _, r := range ranges {
			if t.Hour() >= r[0] && t.Hour() < r[1] {
				return true
			}
		}
		return false
	}
}

var shiftDay = time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

func TestDayWindows_SplitsMorningAndAfternoon(t *testing.T) {
	got := DayWindows(shiftDay, between([2]int{8, 12}, [2]int{14, 18}))
	want := [][2]string{{"08:00", "12:00"}, {"14:00", "18:00"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestDayWindows_ClosedDay(t *testing.T) {
	got := DayWindows(shiftDay, between())
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want empty non-nil", got)
	}
}

func TestDayWindows_OpenUntilMidnight(t *testing.T) {
	got := DayWindows(shiftDay, between([2]int{20, 24}))
	want := [][2]string{{"20:00", "24:00"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestShiftWindows_RewrittenWhenScheduleChanges(t *testing.T) {
	store := newMemStore()
	cfg := testConfig()
	hours := between([2]int{8, 18})
	cfg.Shift = ShiftConfig{Chats: func(t time.Time) bool { return hours(t) }}
	c := New(nil, nil, store, cfg)

	c.RunOnce(context.Background(), time.Date(2026, 12, 18, 7, 0, 0, 0, time.UTC))
	// Dentro de la misma hora no se vuelve a guardar.
	c.RunOnce(context.Background(), time.Date(2026, 12, 18, 7, 30, 0, 0, time.UTC))
	if len(store.shiftSaves) != 1 {
		t.Fatalf("saves = %d, want 1 (solo chats, una vez por hora)", len(store.shiftSaves))
	}
	// Un festivo cargado tarde cambia el horario.
	hours = between([2]int{8, 12})
	c.RunOnce(context.Background(), time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	if len(store.shiftSaves) != 2 {
		t.Fatalf("saves = %d, want 2", len(store.shiftSaves))
	}
	if want := [][2]string{{"08:00", "12:00"}}; !reflect.DeepEqual(store.lastWindows("chats"), want) {
		t.Fatalf("last = %v, want %v", store.lastWindows("chats"), want)
	}
	// Mismo horario en la hora siguiente: se envía pero el almacén dice que no cambió.
	c.RunOnce(context.Background(), time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC))
	if n := len(store.shiftSaves); n != 3 || store.shiftSaves[2].changed {
		t.Fatalf("saves = %d, third changed = %v; want 3 and false", n, store.shiftSaves[len(store.shiftSaves)-1].changed)
	}
	if want := [][2]string{{"08:00", "12:00"}}; !reflect.DeepEqual(store.lastWindows("chats"), want) {
		t.Fatalf("last = %v, want %v", store.lastWindows("chats"), want)
	}
}

func TestShiftWindows_SkippedWhenAlwaysOpen(t *testing.T) {
	store := newMemStore()
	cfg := testConfig()
	open := func(time.Time) bool { return true }
	cfg.Shift = ShiftConfig{Chats: open, Calls: open, Disabled: true}
	New(nil, nil, store, cfg).RunOnce(context.Background(), t0)
	if len(store.shiftSaves) != 0 {
		t.Fatalf("saves = %d, want 0", len(store.shiftSaves))
	}
}

func TestShiftWindows_NilChannelSkippedAndFailureRetried(t *testing.T) {
	store := newMemStore()
	store.failShift = 1
	cfg := testConfig()
	cfg.Shift = ShiftConfig{Calls: between([2]int{8, 18})}
	c := New(nil, nil, store, cfg)
	c.RunOnce(context.Background(), t0) // falla: no marca la hora como hecha
	c.RunOnce(context.Background(), t0.Add(time.Minute))
	if len(store.shiftSaves) != 1 || store.shiftSaves[0].channel != "calls" {
		t.Fatalf("saves = %+v, want one calls save after retry", store.shiftSaves)
	}
}
