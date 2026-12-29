package utils

import "testing"

func TestContainsLink(t *testing.T) {
	for _, s := range []string{
		"https://drive.example.com/file/d/abc", "HTTP://EJEMPLO.COM", "mi orden: www.ejemplo.com/orden",
		"ejemplo.com/s/AbC123", "aquí está docs.ejemplo.com.co/x?y=1", "corto.ly/orden", "corto.tl/ab12", "ejemplo.es/orden",
		"drive.google.com", "está en Drive.Google.com.", "v3.camscanner.com", "camscanner.com", "https://ejemplo.com/?m=ana@ejemplo.com",
	} {
		if !ContainsLink(s) {
			t.Errorf("no detecta el enlace: %q", s)
		}
	}
	for _, s := range []string{
		"", "hola", "15/03/2026", "15.03.2026", "2026-03-15", "1.5/2", "120.5", "Dr.Perez", "Dr.Perez/neurologia", "M.D.", "M.D./Neuro",
		"S.O.S", "gracias.me ayudas", "la orden.es esta", "RM.con/sin contraste", "RM.CEREBRO/CUELLO", "C/C", "S/C",
		"ana@ejemplo.com", "ana @ejemplo.com", "ana@ejemplo.com/3 hijos", "le mando el enlace", "ana@camscanner.com", "camscanner", "google drive", "la orden.es de hoy",
	} {
		if ContainsLink(s) {
			t.Errorf("no es un enlace: %q", s)
		}
	}
}
