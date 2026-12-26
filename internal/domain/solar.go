package domain

import (
	"context"
	"time"
)

// InverterMetric names a per-inverter measurement that not every solar gateway
// can provide.
type InverterMetric string

// Per-inverter measurements a gateway can declare in SolarGateway.
const (
	MetricPower       InverterMetric = "power"
	MetricEnergyToday InverterMetric = "energy_today"
	MetricDCVoltage   InverterMetric = "dc_voltage"
	MetricDCCurrent   InverterMetric = "dc_current"
	MetricACVoltage   InverterMetric = "ac_voltage"
	MetricACFrequency InverterMetric = "ac_frequency"
	MetricTemperature InverterMetric = "temperature"
	MetricSignal      InverterMetric = "signal"
)

// SolarGateway describes the device that collects the inverter readings.
// InverterMetrics lists what it measures per inverter; the InverterDetails
// fields of any other metric are zero because they are unknown, not because
// zero was measured.
type SolarGateway struct {
	Serial          string
	Manufacturer    string
	Model           string
	InverterMetrics []InverterMetric
}

// SolarData is one snapshot from a solar gateway. ProductionWh is the
// cumulative lifetime production. Watt is the current production power.
// Inverters carries per-microinverter status when reachable.
type SolarData struct {
	Gateway      SolarGateway
	ReadingTime  time.Time
	ProductionWh float64
	Watt         float64
	PanelCount   int
	Inverters    []InverterDetails
}

// InverterDetails is one microinverter row, or one row per channel for
// gateways that report channels separately. Adapters convert to base units
// (V, A, Hz, Wh). Fields the gateway has no reading for are zero.
type InverterDetails struct {
	SerialNumber      string
	Chaneid           int
	Producing         bool
	Operating         bool
	Phase             string
	Communicating     bool
	DeviceStatus      []string
	ReportTime        time.Time
	LastReportedWatts int
	MaxReportWatts    int

	// Electrical measurements.
	DCVoltage    float64
	DCCurrent    float64
	ACVoltage    float64
	ACCurrent    float64
	ACFrequency  float64
	TemperatureC int
	LeadingVArs  int
	LaggingVArs  int

	// Energy counters.
	WhToday     int
	WhYesterday int
	WhWeek      int
	WhLifetime  float64

	// Powerline link quality.
	RSSI int
	ISSI int
}

// SolarRepository writes solar gateway snapshots to a storage backend.
type SolarRepository interface {
	StoreSolarData(ctx context.Context, data SolarData) error
	Flush(ctx context.Context) error
	Close() error
}

// SolarReader reads one snapshot from a solar gateway.
type SolarReader interface {
	ReadSolarData(ctx context.Context) (SolarData, error)
}
