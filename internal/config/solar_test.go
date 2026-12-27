package config

import (
	"slices"
	"testing"
	"time"
)

const testECUURL = "http://ecu"

func TestSolarSource_SelectsEnabledGateway(t *testing.T) {
	enphase := EnphaseConfig{Enabled: true, Measurement: "envoy", ScrapeInterval: time.Hour}
	apsystems := APsystemsConfig{Enabled: true, Measurement: "ecu", ScrapeInterval: time.Minute}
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
		{
			"apsystems",
			Config{APsystems: apsystems},
			SolarSource{Name: SolarAPsystems, Enabled: true, Measurement: "ecu", ScrapeInterval: time.Minute},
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
	enphase := EnphaseConfig{
		Enabled: true, EnvoyURL: "https://envoy.local", User: "u", Password: "p", Serial: "s",
		Measurement: "pv", ScrapeInterval: time.Minute,
	}
	apsystems := APsystemsConfig{Enabled: true, ECUURL: testECUURL, Measurement: "solar", ScrapeInterval: time.Minute}
	withECUURL := func(value string) Config {
		cfg := apsystems
		cfg.ECUURL = value
		return Config{APsystems: cfg}
	}
	enphaseToken := enphase
	enphaseToken.User, enphaseToken.Password, enphaseToken.Token = "", "", "t"
	enphaseTokenAndFile := enphaseToken
	enphaseTokenAndFile.TokenFile = "/var/lib/meterlogger/enphase.json"
	enphaseLoginAndFile := enphase
	enphaseLoginAndFile.TokenFile = enphaseTokenAndFile.TokenFile
	enphaseBackfill := enphase
	enphaseBackfill.Backfill = true
	const noURL = "solar (apsystems) source enabled but ECUURL is not an http or https URL with a host"
	tests := []struct {
		name string
		cfg  Config
		want []string
	}{
		{"disabled sections are not checked", Config{}, nil},
		{"enphase valid", Config{Enphase: enphase}, nil},
		{"enphase with a token needs no login", Config{Enphase: enphaseToken}, nil},
		{"enphase login with a token file", Config{Enphase: enphaseLoginAndFile}, nil},
		{"enphase token with a token file", Config{Enphase: enphaseTokenAndFile}, []string{
			"solar (enphase) source enabled but Token and TokenFile are both set; TokenFile is not used with Token",
		}},
		{"apsystems valid", Config{APsystems: apsystems}, nil},
		{"enphase empty", Config{Enphase: EnphaseConfig{Enabled: true}}, []string{
			"solar (enphase) source enabled but EnvoyURL is empty",
			"solar (enphase) source enabled but User is empty and no Token is set",
			"solar (enphase) source enabled but Password is empty and no Token is set",
			"solar (enphase) source enabled but Serial is empty",
			"solar (enphase) source enabled but Measurement is empty",
			"solar (enphase) source enabled but ScrapeInterval is not positive",
		}},
		{"apsystems empty", Config{APsystems: APsystemsConfig{Enabled: true}}, []string{
			"solar (apsystems) source enabled but ECUURL is empty",
			"solar (apsystems) source enabled but Measurement is empty",
			"solar (apsystems) source enabled but ScrapeInterval is not positive",
		}},
		{"address without scheme", withECUURL("192.168.1.50"), []string{noURL}},
		{"address with port but without scheme", withECUURL("192.168.1.50:80"), []string{noURL}},
		{"other scheme", withECUURL("ftp://ecu"), []string{noURL}},
		{"scheme without host", withECUURL("http://"), []string{noURL}},
		{"not a URL", withECUURL("http://ecu:port"), []string{noURL}},
		{"address with port and path", withECUURL("http://192.168.1.50:8080/"), nil},
		{"backfill from a gateway without history", Config{Enphase: enphaseBackfill}, []string{
			"solar (enphase) source enabled but Backfill is set; the Envoy has no history to copy",
		}},
		{"two gateways", Config{Enphase: enphase, APsystems: apsystems}, []string{
			"multiple solar gateways enabled (Enphase, APsystems); enable only one",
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

func TestValidate_SolarBackfillNeedsQuestDB(t *testing.T) {
	cfg := Config{APsystems: APsystemsConfig{
		Enabled: true, Backfill: true, ECUURL: testECUURL, Measurement: "solar", ScrapeInterval: time.Minute,
	}}
	const problem = "solar backfill enabled but only the QuestDB sink can store history"
	if !containsSubstring(Validate(cfg, ""), problem) {
		t.Error("backfill without QuestDB passed validation")
	}
	cfg.QuestDB.Enabled = true
	if containsSubstring(Validate(cfg, ""), problem) {
		t.Error("backfill with QuestDB failed validation")
	}
}
