package config

import (
	"fmt"
	"strings"
	"unicode"
)

// tableNameErrors rejects the measurement names that cannot be written between
// quotes in SQL. The sinks derive their table names from them.
func tableNameErrors(cfg Config) []string {
	names := []struct{ key, value string }{
		{"Heat.Measurement", cfg.Heat.Measurement},
		{"Grid.Measurement", cfg.Grid.Measurement},
		{"Grid.Gas.Measurement", cfg.Grid.Gas.Measurement},
		{"Grid.Water.Measurement", cfg.Grid.Water.Measurement},
		{"Grid.Thermal.Measurement", cfg.Grid.Thermal.Measurement},
		{"Enphase.Measurement", cfg.Enphase.Measurement},
		{"APsystems.Measurement", cfg.APsystems.Measurement},
		{"Ventilation.MeasurementBaseName", cfg.Ventilation.MeasurementBaseName},
	}
	var errs []string
	for _, name := range names {
		if strings.ContainsFunc(name.value, unsafeInTableName) {
			errs = append(errs, fmt.Sprintf(
				"%s %q contains a quote, backtick, backslash, semicolon, whitespace or control character",
				name.key, name.value,
			))
		}
	}
	return errs
}

func unsafeInTableName(r rune) bool {
	return strings.ContainsRune("\"'`\\;", r) || unicode.IsSpace(r) || unicode.IsControl(r)
}
