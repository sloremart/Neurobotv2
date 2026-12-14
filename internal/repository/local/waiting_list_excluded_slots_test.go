package local

import (
	"database/sql"
	"testing"
)

// Migración 052: sin exclusiones se guarda NULL (la entrada avisa como siempre) y un valor
// ilegible se lee como sin exclusiones.
func TestExcludedSlotsEncoding(t *testing.T) {
	if v := encodeExcludedSlots(nil); v.Valid {
		t.Errorf("nil debe ser NULL, got %q", v.String)
	}
	v := encodeExcludedSlots([]string{"712|20|202612010800"})
	if !v.Valid || v.String != `["712|20|202612010800"]` {
		t.Fatalf("encode = %+v", v)
	}
	if got := decodeExcludedSlots(v); len(got) != 1 || got[0] != "712|20|202612010800" {
		t.Errorf("decode = %v", got)
	}
	if got := decodeExcludedSlots(sql.NullString{}); got != nil {
		t.Errorf("NULL = %v, want nil", got)
	}
	if got := decodeExcludedSlots(sql.NullString{String: "{roto", Valid: true}); got != nil {
		t.Errorf("ilegible = %v, want nil", got)
	}
}
