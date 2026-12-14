package results

import "testing"

func TestNameMatches(t *testing.T) {
	juan := PatientName{First: "JUAN", FirstSurname: "PÉREZ", SecondSurname: "GÓMEZ"}
	ana := PatientName{First: "ANA", Second: "LUCÍA", FirstSurname: "RUIZ"}
	cases := []struct {
		name string
		p    PatientName
		api  string
		want bool
	}{
		// Formato: signos, espacios, orden, tildes y mayúsculas no cuentan.
		{"orden distinto", juan, "Perez Gomez Juan Carlos", true},
		{"coma pegada", juan, "PEREZ, JUAN", true},
		{"separador DICOM", juan, "PEREZ^JUAN", true},
		{"guion", juan, "PEREZ-GOMEZ  JUAN", true},
		{"nombre pegado", PatientName{First: "Ana", FirstSurname: "Perez"}, "ANAMARIA PEREZ", true},
		// Una letra distinta, de más, de menos o cambiada de lugar.
		{"letra distinta", juan, "PERES JUAN", true},
		{"letra de más", juan, "PEREEZ JUAN", true},
		{"letra de menos", PatientName{First: "LUZ", FirstSurname: "RODRIGUEZ"}, "RODRIGEZ LUZ", true},
		{"letras cambiadas", PatientName{First: "JOHN", Second: "FREDY", FirstSurname: "ROA"}, "JHON FREDI", true},
		{"dos letras distintas", juan, "PORRAS JUAN", false},
		{"palabra corta exacta", PatientName{First: "LUZ", FirstSurname: "ROA"}, "LUZ ROJ", false},
		// Ñ dañada.
		{"eñe como n", PatientName{First: "EVA", FirstSurname: "MUÑOZ"}, "MUNOZ EVA", true},
		{"eñe como interrogación", PatientName{First: "EVA", FirstSurname: "MUÑOZ"}, "MU?OZ EVA", true},
		{"eñe como reemplazo", PatientName{First: "EVA", FirstSurname: "MUÑOZ"}, "MU�OZ EVA", true},
		{"eñe en dos caracteres", PatientName{First: "EVA", FirstSurname: "MUÑOZ"}, "MUÃ‘OZ EVA", true},
		{"tilde combinada", juan, "PÉREZ JUAN", true},
		// Cualquiera de los dos apellidos.
		{"solo el segundo apellido", juan, "GOMEZ JUAN", true},
		{"apellido compuesto", PatientName{First: "EVA", FirstSurname: "DE LA CRUZ"}, "CRUZ EVA", true},
		{"la partícula sola no vale", PatientName{First: "EVA", FirstSurname: "DE LA CRUZ"}, "MARIA DE LA HOZ", false},
		{"los dos apellidos en un campo", PatientName{First: "EVA", FirstSurname: "PEREZ GOMEZ"}, "GOMEZ EVA", true},
		{"compuesto a medias con segundo apellido", PatientName{First: "EVA", FirstSurname: "SAN MARTIN", SecondSurname: "RUIZ"}, "MARTIN LOPEZ", false},
		// Los dos nombres, sin ningún apellido.
		{"cambió de apellido", ana, "ANA LUCIA DE TORRES", true},
		{"los dos nombres en un campo", PatientName{First: "ANA LUCIA", FirstSurname: "RUIZ"}, "TORRES ANA LUCIA", true},
		{"un solo nombre no basta", ana, "ANA TORRES", false},
		{"nombre único no basta", juan, "JUAN TORRES", false},
		{"una palabra no vale por dos nombres", PatientName{First: "MARIA", Second: "MARINA", FirstSurname: "RUIZ"}, "MARIA TORRES", false},
		// Otra persona, o sin datos para comparar.
		{"otra persona", juan, "MARIA LOPEZ", false},
		{"servicio sin nombre", juan, " - ", false},
		{"SIESA sin nombre", PatientName{}, "JUAN PEREZ", false},
		{"SIESA solo con signos", PatientName{First: ".", FirstSurname: "-"}, ". -", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.p.Matches(c.api); got != c.want {
				t.Errorf("Matches(%q) = %v, want %v", c.api, got, c.want)
			}
		})
	}
}

// El motivo del rechazo se registra sin nombres.
func TestMismatchReason(t *testing.T) {
	juan := PatientName{First: "JUAN", FirstSurname: "PEREZ"}
	for _, c := range []struct {
		p    PatientName
		apis []string
		want string
	}{
		{juan, []string{"", " . "}, MismatchServiceNoName},
		{PatientName{First: "JUAN"}, []string{"JUAN PEREZ"}, MismatchSIESANoSurname},
		{juan, []string{"MARIA RUIZ", "JUAN TORRES"}, MismatchOnlyGivenName},
		{juan, []string{"MARIA RUIZ"}, MismatchNothing},
	} {
		if got := c.p.MismatchReason(c.apis); got != c.want {
			t.Errorf("MismatchReason(%v) = %q, want %q", c.apis, got, c.want)
		}
	}
}
