package voiceagent

import "testing"

func TestMobilePhone(t *testing.T) {
	forwarded := []string{"+576015550100", "+573000000999"}
	for _, tc := range []struct{ raw, want string }{
		{"3001234567", "+573001234567"},
		{"300 123 45 67", "+573001234567"},
		{"573001234567", "+573001234567"},
		{"+573001234567", "+573001234567"},
		{"+57 (300) 123-4567", "+573001234567"},
		{"6011234567", ""},            // fijo
		{"300123456", ""},             // 9 dígitos
		{"30012345678", ""},           // 11 dígitos
		{"anonymous", ""},             // sin dígitos
		{"", ""},                      // vacío
		{"3001234567 3109999999", ""}, // dos números: no se adivina
		{"3000000999", ""},            // el desviado
		{"+573000000999", ""},         // el desviado con formato
		{"576015550100", ""},          // otro desviado
	} {
		if got := MobilePhone(tc.raw, forwarded); got != tc.want {
			t.Errorf("MobilePhone(%q) = %q, quería %q", tc.raw, got, tc.want)
		}
	}
}
