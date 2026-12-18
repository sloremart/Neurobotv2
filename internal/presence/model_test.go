package presence

import "testing"

func TestNormalizeEmail(t *testing.T) {
	cases := []struct{ in, want string }{
		{" Ana@X.COM ", "ana@x.com"},
		{"", ""},
		{"a b@x.com", "ab@x.com"},
	}
	for _, c := range cases {
		if got := NormalizeEmail(c.in); got != c.want {
			t.Errorf("NormalizeEmail(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNectarStatus(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		presence   string
		canReceive *bool
		want       Status
		wantRaw    string
	}{
		{"available", nil, StatusAvailable, "available"},
		{"available", &no, StatusAway, "available/sin_senal"},
		{"available", &yes, StatusAvailable, "available"},
		{"Online", nil, StatusAvailable, "Online"},
		{"online", &no, StatusAway, "online/sin_senal"},
		{"busy", nil, StatusBusy, "busy"},
		{"busy", &no, StatusBusy, "busy/sin_senal"},
		{"AWAY", nil, StatusAway, "AWAY"},
		{"offline", &no, StatusOffline, "offline/sin_senal"},
		{"offline", nil, StatusOffline, "offline"},
		{"raro", nil, StatusUnknown, "raro"},
		{"", nil, StatusUnknown, ""},
	}
	for _, c := range cases {
		if got := NectarStatus(c.presence, c.canReceive); got != c.want {
			t.Errorf("NectarStatus(%q) = %q, want %q", c.presence, got, c.want)
		}
		if got := NectarRaw(c.presence, c.canReceive); got != c.wantRaw {
			t.Errorf("NectarRaw(%q) = %q, want %q", c.presence, got, c.wantRaw)
		}
	}
}

func TestBirdStatus(t *testing.T) {
	cases := []struct {
		status, activity string
		want             Status
	}{
		{"away", "not-available", StatusAway}, // lectura real del 2026-12-17
		{"active", "available", StatusAvailable},
		{"away", "available", StatusAvailable},
		{"active", "in-call", StatusBusy},
		{"away", "", StatusAway},
		{"out-of-office", "", StatusAway},
		{"offline", "", StatusOffline},
		{"inactive", "x", StatusOffline},
		{"active", "", StatusAvailable},
		{"ACTIVE", "", StatusAvailable},
		{"", "", StatusUnknown},
		{"raro", "", StatusUnknown},
		// La actividad manda: una activity distinta de available/in-call no recibe llamadas.
		{"active", "not-available", StatusAway},
		{"", "not-available", StatusAway},
		{"offline", "not-available", StatusOffline},
	}
	for _, c := range cases {
		if got := BirdStatus(c.status, c.activity); got != c.want {
			t.Errorf("BirdStatus(%q,%q) = %q, want %q", c.status, c.activity, got, c.want)
		}
	}
}
