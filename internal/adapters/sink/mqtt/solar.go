package mqtt

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// Microinverters report every five minutes and go offline after dark. Their
// live sensors expire after a few missed reports instead of keeping the last
// value all night.
const (
	inverterReportInterval = 5 * time.Minute
	missedInverterReports  = 3
)

// SolarWriter implements domain.SolarRepository over MQTT.
type SolarWriter struct {
	client         *Client
	measurement    string
	logger         *slog.Logger
	announced      *onceRegistry
	inverterExpiry time.Duration
}

// NewSolarWriter creates a solar snapshot writer. The gateway snapshot is
// published on <TopicPrefix>/<measurement>; each microinverter on
// <TopicPrefix>/<measurement>_inverters/<inverter_serial>.
func NewSolarWriter(
	client *Client, measurement string, scrapeInterval time.Duration, logger *slog.Logger,
) *SolarWriter {
	return &SolarWriter{
		client:         client,
		measurement:    measurement,
		logger:         logger,
		announced:      newOnceRegistry(),
		inverterExpiry: missedInverterReports * max(scrapeInterval, inverterReportInterval),
	}
}

// solarPayload is the flat JSON state message for one gateway snapshot. Field
// names match the SQL sink columns.
type solarPayload struct {
	TS           string  `json:"ts"`
	EnvoySerial  string  `json:"envoy_serial"`
	ProductionWh float64 `json:"production_wh"`
	Watt         float64 `json:"watt"`
	PanelCount   int     `json:"panel_count"`
}

// inverterPayload is the flat JSON state message for one microinverter row.
// Field names match the SQL sink's inverter table columns.
type inverterPayload struct {
	TS             string  `json:"ts"`
	EnvoySerial    string  `json:"envoy_serial"`
	InverterSerial string  `json:"inverter_serial"`
	ChannelID      int     `json:"channel_id"`
	Operating      bool    `json:"operating"`
	Communicating  bool    `json:"communicating"`
	Producing      bool    `json:"producing"`
	Phase          string  `json:"phase"`
	Watts          int     `json:"watts"`
	PeakWatts      int     `json:"peak_watts"`
	Status         string  `json:"status"`
	DCVoltage      float64 `json:"dc_voltage"`
	DCCurrent      float64 `json:"dc_current"`
	ACVoltage      float64 `json:"ac_voltage"`
	ACCurrent      float64 `json:"ac_current"`
	ACFrequency    float64 `json:"ac_frequency"`
	TemperatureC   int     `json:"temperature_c"`
	LeadingVArs    int     `json:"leading_vars"`
	LaggingVArs    int     `json:"lagging_vars"`
	WhToday        int     `json:"wh_today"`
	WhYesterday    int     `json:"wh_yesterday"`
	WhWeek         int     `json:"wh_week"`
	WhLifetime     float64 `json:"wh_lifetime"`
	RSSI           int     `json:"rssi"`
	ISSI           int     `json:"issi"`
}

// StoreSolarData publishes the gateway snapshot and one message per
// microinverter. Sensors are announced to Home Assistant on first sight of
// each serial.
func (w *SolarWriter) StoreSolarData(ctx context.Context, d domain.SolarData) error {
	topic := w.client.stateTopic(w.measurement)
	if err := w.announceGateway(ctx, topic, d); err != nil {
		return err
	}
	w.logger.DebugContext(ctx, "mqtt: publishing solar snapshot", slog.String("topic", topic))
	err := w.client.publishState(ctx, topic, solarPayload{
		TS:           d.ReadingTime.Format(time.RFC3339),
		EnvoySerial:  d.Gateway.Serial,
		ProductionWh: d.ProductionWh,
		Watt:         d.Watt,
		PanelCount:   d.PanelCount,
	})

	errs := []error{err}
	for _, inv := range d.Inverters {
		errs = append(errs, w.storeInverter(ctx, d, inv))
	}
	return errors.Join(errs...)
}

func (w *SolarWriter) storeInverter(
	ctx context.Context, d domain.SolarData, inv domain.InverterDetails,
) error {
	topic := w.client.stateTopic(w.measurement+"_inverters", sanitizeID(inv.SerialNumber))
	if err := w.announceInverter(ctx, topic, d, inv); err != nil {
		return err
	}
	return w.client.publishState(ctx, topic, inverterPayload{
		TS:             inv.ReportTime.Format(time.RFC3339),
		EnvoySerial:    d.Gateway.Serial,
		InverterSerial: inv.SerialNumber,
		ChannelID:      inv.Chaneid,
		Operating:      inv.Operating,
		Communicating:  inv.Communicating,
		Producing:      inv.Producing,
		Phase:          inv.Phase,
		Watts:          inv.LastReportedWatts,
		PeakWatts:      inv.MaxReportWatts,
		Status:         strings.Join(inv.DeviceStatus, ","),
		DCVoltage:      inv.DCVoltage,
		DCCurrent:      inv.DCCurrent,
		ACVoltage:      inv.ACVoltage,
		ACCurrent:      inv.ACCurrent,
		ACFrequency:    inv.ACFrequency,
		TemperatureC:   inv.TemperatureC,
		LeadingVArs:    inv.LeadingVArs,
		LaggingVArs:    inv.LaggingVArs,
		WhToday:        inv.WhToday,
		WhYesterday:    inv.WhYesterday,
		WhWeek:         inv.WhWeek,
		WhLifetime:     inv.WhLifetime,
		RSSI:           inv.RSSI,
		ISSI:           inv.ISSI,
	})
}

func (w *SolarWriter) announceGateway(ctx context.Context, topic string, d domain.SolarData) error {
	if d.Gateway.Serial == "" || !w.announced.claim(d.Gateway.Serial) {
		return nil
	}
	id := solarNodeID(d.Gateway.Serial)
	sensors := []sensor{
		{
			field: "production_wh", name: "Lifetime production",
			deviceClass: classEnergy, stateClass: stateTotalIncreasing, unit: unitWh,
		},
		{field: "watt", name: "Production power", deviceClass: classPower, stateClass: stateMeasurement, unit: unitW},
		{field: "panel_count", name: "Panel count", stateClass: stateMeasurement, diagnostic: true},
	}
	if err := w.client.publishDiscovery(ctx, id, solarDevice(d.Gateway), topic, sensors); err != nil {
		w.announced.release(d.Gateway.Serial)
		return err
	}
	return nil
}

// announceInverter adds the sensors of one microinverter to the gateway device,
// keyed by the inverter serial.
func (w *SolarWriter) announceInverter(
	ctx context.Context, topic string, d domain.SolarData, inv domain.InverterDetails,
) error {
	key := "inverter_" + inv.SerialNumber
	if inv.SerialNumber == "" || !w.announced.claim(key) {
		return nil
	}
	sensors := inverterSensors(inv.SerialNumber, d.Gateway.InverterMetrics, w.inverterExpiry)
	if err := w.client.publishDiscovery(
		ctx, solarNodeID(d.Gateway.Serial), solarDevice(d.Gateway), topic, sensors,
	); err != nil {
		w.announced.release(key)
		return err
	}
	return nil
}

// inverterSensors returns the sensors for the metrics the gateway provides.
// Live sensors expire. Counters do not: their last value stays correct.
func inverterSensors(serial string, metrics []domain.InverterMetric, expiry time.Duration) []sensor {
	available := []struct {
		metric domain.InverterMetric
		live   bool
		sensor sensor
	}{
		{domain.MetricPower, true, sensor{
			field: "watts", name: "power",
			deviceClass: classPower, stateClass: stateMeasurement, unit: unitW,
		}},
		{domain.MetricEnergyToday, false, sensor{
			field: "wh_today", name: "energy today",
			deviceClass: classEnergy, stateClass: stateTotalIncreasing, unit: unitWh,
		}},
		{domain.MetricDCVoltage, true, sensor{
			field: "dc_voltage", name: "DC voltage",
			deviceClass: classVoltage, stateClass: stateMeasurement, unit: unitVolt, diagnostic: true,
		}},
		{domain.MetricDCCurrent, true, sensor{
			field: "dc_current", name: "DC current",
			deviceClass: classCurrent, stateClass: stateMeasurement, unit: unitAmpere, diagnostic: true,
		}},
		{domain.MetricACVoltage, true, sensor{
			field: "ac_voltage", name: "AC voltage",
			deviceClass: classVoltage, stateClass: stateMeasurement, unit: unitVolt, diagnostic: true,
		}},
		{domain.MetricACFrequency, true, sensor{
			field: "ac_frequency", name: "AC frequency",
			deviceClass: classFrequency, stateClass: stateMeasurement, unit: unitHertz, diagnostic: true,
		}},
		{domain.MetricTemperature, true, sensor{
			field: "temperature_c", name: "temperature",
			deviceClass: classTemperature, stateClass: stateMeasurement, unit: unitCelsius, diagnostic: true,
		}},
		{domain.MetricSignal, true, sensor{
			field: "rssi", name: "signal",
			deviceClass: classSignal, stateClass: stateMeasurement, diagnostic: true,
		}},
	}

	var sensors []sensor
	for _, a := range available {
		if !slices.Contains(metrics, a.metric) {
			continue
		}
		s := a.sensor
		s.id = "inverter_" + sanitizeID(serial) + "_" + s.field
		s.name = "Inverter " + serial + " " + s.name
		if a.live {
			s.expireAfter = expiry
		}
		sensors = append(sensors, s)
	}
	return sensors
}

func solarNodeID(gatewaySerial string) string {
	return sanitizeID("meterlogger_solar_" + gatewaySerial)
}

func solarDevice(g domain.SolarGateway) deviceInfo {
	return deviceInfo{
		Identifiers:  []string{solarNodeID(g.Serial)},
		Name:         g.Manufacturer + " " + g.Model + " " + g.Serial,
		Manufacturer: g.Manufacturer,
		Model:        g.Model,
	}
}

// Flush is a no-op; every publish goes straight to the broker.
func (w *SolarWriter) Flush(_ context.Context) error { return nil }

// Close is a no-op; the shared Client is closed at process shutdown.
func (w *SolarWriter) Close() error { return nil }
