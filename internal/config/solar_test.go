package config

import (
	"slices"
	"testing"
	"time"
)

func TestSolarSource_SelectsEnabledGateway(t *testing.T) {
	enphase := EnphaseConfig{Enabled: true, Measurement: "envoy", ScrapeInterval: time.Hour}
	tests := []struct {
		name string
		cfg  Config
		want SolarSource
	}{
		{"none enabled", Config{}, SolarSource{Name: SolarEnphase}},
		{
			"enphase",
			Config{Enphase: enphase},
			SolarSource{Name: SolarEnphase, Enabled: true, Measurement: "envoy", ScrapeInterval: time.Hour},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.cfg.SolarSource()
			if got.Name != tt.want.Name || got.Enabled != tt.want.Enabled ||
				got.Measurement != tt.want.Measurement || got.ScrapeInterval != tt.want.ScrapeInterval {
				t.Errorf("SolarSource() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSolarFieldErrors(t *testing.T) {
	enphase := EnphaseConfig{Enabled: true, EnvoyURL: "http://envoy", User: "u", Password: "p", Serial: "s"}
	tests := []struct {
		name string
		cfg  Config
		want []string
	}{
		{"disabled sections are not checked", Config{}, nil},
		{"enphase valid", Config{Enphase: enphase}, nil},
		{"enphase empty", Config{Enphase: EnphaseConfig{Enabled: true}}, []string{
			"solar (enphase) source enabled but EnvoyURL is empty",
			"solar (enphase) source enabled but User is empty",
			"solar (enphase) source enabled but Password is empty",
			"solar (enphase) source enabled but Serial is empty",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := solarFieldErrors(tt.cfg.SolarSources()); !slices.Equal(got, tt.want) {
				t.Errorf("solarFieldErrors() = %q, want %q", got, tt.want)
			}
		})
	}
}
