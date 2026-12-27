package config

import "testing"

func TestTableNameErrors(t *testing.T) {
	tests := []struct {
		name    string
		wantErr bool
	}{
		{"", false},
		{"zon", false},
		{"solar_2", false},
		{"solar-roof.east", false},
		{"zonnepanelen/dak", false},
		{"énergie", false},
		{`solar"; DROP TABLE x`, true},
		{`solar"x`, true},
		{"solar'x", true},
		{"solar`x", true},
		{`solar\x`, true},
		{"solar;x", true},
		{"solar x", true},
		{"solar\tx", true},
		{"solar\nx", true},
		{"solar\x00x", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configs := map[string]Config{
				"Heat.Measurement":                {Heat: HeatConfig{Measurement: tt.name}},
				"Grid.Measurement":                {Grid: GridConfig{Measurement: tt.name}},
				"Grid.Gas.Measurement":            {Grid: GridConfig{Gas: GasConfig{Measurement: tt.name}}},
				"Grid.Water.Measurement":          {Grid: GridConfig{Water: WaterConfig{Measurement: tt.name}}},
				"Grid.Thermal.Measurement":        {Grid: GridConfig{Thermal: ThermalConfig{Measurement: tt.name}}},
				"Enphase.Measurement":             {Enphase: EnphaseConfig{Measurement: tt.name}},
				"APsystems.Measurement":           {APsystems: APsystemsConfig{Measurement: tt.name}},
				"Ventilation.MeasurementBaseName": {Ventilation: VentilationConfig{MeasurementBaseName: tt.name}},
			}
			for key, cfg := range configs {
				if got := containsSubstring(Validate(cfg, ""), key+" "); got != tt.wantErr {
					t.Errorf("%s = %q rejected: %t, want %t", key, tt.name, got, tt.wantErr)
				}
			}
		})
	}
}
