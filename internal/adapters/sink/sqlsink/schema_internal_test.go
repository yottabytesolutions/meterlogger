package sqlsink

import "testing"

func TestKeyNameLeavesOutTheSchema(t *testing.T) {
	tests := map[string]string{"heat": "heat_key", "metering.heat": "heat_key"}
	for table, want := range tests {
		if got := (tableDef{name: table}).keyName(); got != want {
			t.Errorf("keyName of %q = %q, want %q", table, got, want)
		}
	}
}
