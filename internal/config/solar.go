package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Solar gateway names, equal to their configuration section.
const (
	SolarEnphase   = "Enphase"
	SolarAPsystems = "APsystems"
)

// DefaultEnphaseTokenFile is where the Docker image and the systemd unit
// provide a writable directory.
//
//nolint:gosec // G101: a file path, not a credential
const DefaultEnphaseTokenFile = "/var/lib/meterlogger/enphase-token.json"

// withDefaultTokenFile is not a viper default: a configured Token needs no
// file, and a TokenFile next to it must stay recognisable as a mistake.
func (c EnphaseConfig) withDefaultTokenFile() EnphaseConfig {
	if c.Token == "" && c.TokenFile == "" {
		c.TokenFile = DefaultEnphaseTokenFile
	}
	return c
}

// SolarSource is the brand-independent view of one solar gateway section.
// Everything outside the section itself works with this view, so a new brand
// only has to provide one. Problems lists what keeps the section from working.
type SolarSource struct {
	Name           string
	Enabled        bool
	Measurement    string
	ScrapeInterval time.Duration
	Backfill       bool
	Problems       []string
}

// SolarSources returns every supported solar gateway, the default one first.
func (c Config) SolarSources() []SolarSource {
	return []SolarSource{
		c.Enphase.solarSource(),
		c.APsystems.solarSource(),
	}
}

// SolarSource returns the enabled solar gateway. Without one it returns the
// default, so that --source solar works without an Enabled flag.
func (c Config) SolarSource() SolarSource {
	sources := c.SolarSources()
	for _, source := range sources {
		if source.Enabled {
			return source
		}
	}
	return sources[0]
}

func (c EnphaseConfig) solarSource() SolarSource {
	return SolarSource{
		Name:           SolarEnphase,
		Enabled:        c.Enabled,
		Measurement:    c.Measurement,
		ScrapeInterval: c.ScrapeInterval,
		Backfill:       c.Backfill,
		Problems: problems(
			gatewayURL("EnvoyURL", c.EnvoyURL),
			check{c.Token == "" && c.User == "", "User is empty and no Token is set"},
			check{c.Token == "" && c.Password == "", "Password is empty and no Token is set"},
			check{
				c.Token != "" && c.TokenFile != "",
				"Token and TokenFile are both set; TokenFile is not used with Token",
			},
			check{c.Serial == "", "Serial is empty"},
			check{c.Measurement == "", "Measurement is empty"},
			check{c.ScrapeInterval <= 0, "ScrapeInterval is not positive"},
			check{c.Backfill, "Backfill is set; the Envoy has no history to copy"},
		),
	}
}

func (c APsystemsConfig) solarSource() SolarSource {
	return SolarSource{
		Name:           SolarAPsystems,
		Enabled:        c.Enabled,
		Measurement:    c.Measurement,
		ScrapeInterval: c.ScrapeInterval,
		Backfill:       c.Backfill,
		Problems: problems(
			gatewayURL("ECUURL", c.ECUURL),
			check{c.Measurement == "", "Measurement is empty"},
			check{c.ScrapeInterval <= 0, "ScrapeInterval is not positive"},
		),
	}
}

type check struct {
	failed  bool
	problem string
}

func problems(checks ...check) []string {
	var found []string
	for _, c := range checks {
		if c.failed {
			found = append(found, c.problem)
		}
	}
	return found
}

// gatewayURL leaves the value out of the problem: it can hold credentials.
func gatewayURL(key, value string) check {
	if value == "" {
		return check{true, key + " is empty"}
	}
	parsed, err := url.Parse(value)
	usable := err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
	return check{!usable, key + " is not an http or https URL with a host"}
}

// solarFieldErrors checks every enabled solar gateway. Only one can run, since
// a process has a single solar source.
func solarFieldErrors(sources []SolarSource) []string {
	var errs, enabled []string
	for _, source := range sources {
		if !source.Enabled {
			continue
		}
		enabled = append(enabled, source.Name)
		for _, problem := range source.Problems {
			errs = append(errs, fmt.Sprintf("solar (%s) source enabled but %s", strings.ToLower(source.Name), problem))
		}
	}
	if len(enabled) > 1 {
		errs = append(errs, fmt.Sprintf(
			"multiple solar gateways enabled (%s); enable only one", strings.Join(enabled, ", "),
		))
	}
	return errs
}
