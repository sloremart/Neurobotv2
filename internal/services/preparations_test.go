package services

import (
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func prep(name, text, video string) PrepItem {
	return PrepItem{Name: name, Procedure: &domain.Procedure{Preparation: text, VideoURL: video}}
}

// La misma preparación se escribe una sola vez, con los estudios a los que aplica. Solo se ignoran los
// espacios: una sola palabra o cifra distinta la deja aparte.
func TestRenderPreparations(t *testing.T) {
	cases := []struct {
		name  string
		items []PrepItem
		want  string
	}{
		{"una", []PrepItem{prep("EMG", "Ayuno de 8 horas", "https://v/1")}, "\n- Para *EMG*: Ayuno de 8 horas\n  📹 Video: https://v/1"},
		{
			"tres iguales salvo espacios",
			[]PrepItem{prep("RM CEREBRO", "Ropa cómoda.\tSin metales", ""), prep("RM CERVICAL", "Ropa cómoda. Sin metales ", ""), prep("RM LUMBAR", "Ropa cómoda. Sin metales", "")},
			"\n- Para *RM CEREBRO*, *RM CERVICAL* y *RM LUMBAR*: Ropa cómoda.\tSin metales",
		},
		{
			"una cifra distinta no se junta",
			[]PrepItem{prep("A", "Ayuno de 6 horas", ""), prep("B", "Ayuno de 8 horas", "")},
			"\n- Para *A*: Ayuno de 6 horas\n- Para *B*: Ayuno de 8 horas",
		},
		{
			"con videos distintos, cada estudio conserva el suyo",
			[]PrepItem{prep("A", "Ayuno", "https://v/1"), prep("B", "Ayuno", "https://v/2"), prep("C", "Ayuno", "https://v/1")},
			"\n- Para *A* y *C*: Ayuno\n  📹 Video: https://v/1\n- Para *B*: Ayuno\n  📹 Video: https://v/2",
		},
		{"sin preparación no sale, ni su video", []PrepItem{prep("A", " ", "https://v/1")}, ""},
		{"el mismo nombre no se repite", []PrepItem{prep("VIDEO", "Cabello limpio", ""), prep("VIDEO", "Cabello limpio", "")}, "\n- Para *VIDEO*: Cabello limpio"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RenderPreparations(tc.items, "-", "Video"); got != tc.want {
				t.Fatalf("got\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}
