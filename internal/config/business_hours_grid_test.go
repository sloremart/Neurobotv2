package config

import "testing"

// OpenHourGrid: celdas [día 0=domingo..6][hora] con alguna ventana de atención abierta, para marcar el
// mapa de calor; la semana cerrada no abre ninguna.
func TestOpenHourGrid(t *testing.T) {
	g := DefaultBusinessHours().OpenHourGrid()
	if !g[2][10] || g[2][23] || g[0][3] {
		t.Errorf("martes 10 h abierto, martes 23 h y domingo 3 h cerrados: %v %v %v", g[2][10], g[2][23], g[0][3])
	}
	closed := BusinessHours{closed: true}.OpenHourGrid()
	for d := range closed {
		for h := range closed[d] {
			if closed[d][h] {
				t.Fatalf("semana cerrada: día %d hora %d abierta", d, h)
			}
		}
	}
}
