// Package enphase implements the Enphase Envoy solar reader. It queries the
// local Envoy gateway over HTTPS for production and inverter inventory data,
// with a token that is either configured or requested from enphaseenergy.com
// and kept. Token handling, TLS handling, and HTTP client tuning live here so
// the rest of the project sees only domain types.
package enphase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	productionTypeInverters = "inverters"
	deviceTypePCU           = "PCU"
	deviceNamePCU           = "pcu"

	// milliUnit converts the Envoy's milli-scaled integers (mV, mA, mHz) to
	// base units (V, A, Hz).
	milliUnit = 1000.0
	// joulesPerWattHour converts joules to watt-hours (1 Wh = 3600 J).
	joulesPerWattHour = 3600.0
)

// Config holds the connection parameters for an Enphase Envoy gateway.
type Config struct {
	EnvoyURL string
	Serial   string
}

// TokenSource supplies the bearer token for the gateway and learns what the
// gateway made of it.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
	Rejected(ctx context.Context, token string)
	Accepted(ctx context.Context)
}

type EnvoyReader struct {
	serial  string
	gateway gateway
	tokens  TokenSource
	logger  *slog.Logger
}

func NewEnvoyReader(cfg Config, tokens TokenSource, logger *slog.Logger) *EnvoyReader {
	return &EnvoyReader{
		serial:  cfg.Serial,
		gateway: newGateway(cfg.EnvoyURL, logger),
		tokens:  tokens,
		logger:  logger,
	}
}

func (e *EnvoyReader) ReadSolarData(ctx context.Context) (domain.SolarData, error) {
	token, err := e.tokens.Token(ctx)
	if err != nil {
		return domain.SolarData{}, err
	}
	data, err := e.read(ctx, token)
	if errors.Is(err, errTokenRejected) {
		e.tokens.Rejected(ctx, token)
		return domain.SolarData{}, fmt.Errorf("%w: %w", domain.ErrDeviceUnavailable, err)
	}
	if err != nil {
		return domain.SolarData{}, err
	}
	e.tokens.Accepted(ctx)
	return data, nil
}

func (e *EnvoyReader) read(ctx context.Context, token string) (domain.SolarData, error) {
	meterData, err := e.getMeterData(ctx, token)
	if err != nil {
		e.logger.ErrorContext(ctx, "Failed to get meter data", slog.Any("error", err))
		return domain.SolarData{}, err
	}

	inventoryData, err := e.getInventoryData(ctx, token)
	if err != nil {
		e.logger.ErrorContext(ctx, "Failed to get inventory data", slog.Any("error", err))
		return domain.SolarData{}, err
	}

	inverterData, err := e.getInverterData(ctx, token)
	if err != nil {
		e.logger.ErrorContext(ctx, "Failed to get inverter data", slog.Any("error", err))
		return domain.SolarData{}, err
	}

	// device_data is supplementary: it enriches inverter rows with electrical
	// readings but the aggregate and per-panel watts come from the endpoints
	// above. A failure here (older firmware without the endpoint, or a stalled
	// Envoy) must not take down solar collection. Log and continue with empty
	// electrical fields.
	deviceData, err := e.getDeviceData(ctx, token)
	if err != nil {
		e.logger.WarnContext(ctx, "Failed to get device data, continuing without electrical fields",
			slog.Any("error", err))
		deviceData = nil
	}

	var inverterProductionData *Production
	for _, production := range meterData.Production {
		if production.Type == productionTypeInverters {
			inverterProductionData = &production
			break
		}
	}

	serialLookup := make(map[string]Device)
	for _, device := range *inventoryData {
		if device.Type == deviceTypePCU {
			for _, inv := range device.Devices {
				serialLookup[inv.SerialNum] = inv
			}
		}
	}

	if inverterProductionData == nil {
		e.logger.ErrorContext(ctx, "Inverter Production data not found")
		return domain.SolarData{}, errors.New("inverters data not found")
	}

	deviceLookup := deviceDataBySerial(deviceData)

	inverters := make([]domain.InverterDetails, len(*inverterData))
	for i, inverter := range *inverterData {
		invDetails := serialLookup[inverter.SerialNumber]
		inverters[i] = domain.InverterDetails{
			SerialNumber:      inverter.SerialNumber,
			Chaneid:           invDetails.Chaneid,
			Producing:         invDetails.Producing,
			Operating:         invDetails.Operating,
			Phase:             invDetails.Phase,
			Communicating:     invDetails.Communicating,
			DeviceStatus:      invDetails.DeviceStatus,
			ReportTime:        time.Unix(int64(inverter.LastReportDate), 0),
			LastReportedWatts: inverter.LastReportWatts,
			MaxReportWatts:    inverter.MaxReportWatts,
		}
		if reading, ok := deviceLookup[inverter.SerialNumber]; ok {
			applyDeviceData(&inverters[i], reading)
		}
	}

	return domain.SolarData{
		Gateway:      e.solarGateway(),
		ReadingTime:  time.Unix(int64(inverterProductionData.ReadingTime), 0),
		ProductionWh: inverterProductionData.WhLifetime,
		Watt:         inverterProductionData.WNow,
		PanelCount:   inverterProductionData.ActiveCount,
		Inverters:    inverters,
	}, nil
}

func (e *EnvoyReader) solarGateway() domain.SolarGateway {
	return domain.SolarGateway{
		Serial:       e.serial,
		Manufacturer: "Enphase",
		Model:        "Envoy",
		InverterMetrics: []domain.InverterMetric{
			domain.MetricPower,
			domain.MetricEnergyToday,
			domain.MetricDCVoltage,
			domain.MetricDCCurrent,
			domain.MetricACVoltage,
			domain.MetricACFrequency,
			domain.MetricTemperature,
			domain.MetricSignal,
		},
	}
}

func (e *EnvoyReader) getInverterData(ctx context.Context, token string) (*InverterData, error) {
	rawInverterData, err := e.gateway.get(ctx, inverterDataPath, token)
	if err != nil {
		return nil, fmt.Errorf("failed to get inverter data: %w", err)
	}

	return unmarshalInverterData(rawInverterData)
}

func (e *EnvoyReader) getInventoryData(ctx context.Context, token string) (*InventoryData, error) {
	rawInventory, err := e.gateway.get(ctx, inventoryDataPath, token)
	if err != nil {
		return nil, fmt.Errorf("failed to get inventory data: %w", err)
	}

	return unmarshalInventoryData(rawInventory)
}

func (e *EnvoyReader) getDeviceData(ctx context.Context, token string) (DeviceData, error) {
	rawDeviceData, err := e.gateway.get(ctx, deviceDataPath, token)
	if err != nil {
		return nil, fmt.Errorf("failed to get device data: %w", err)
	}

	return unmarshalDeviceData(rawDeviceData)
}

func (e *EnvoyReader) getMeterData(ctx context.Context, token string) (*MeterReading, error) {
	rawProductionData, err := e.gateway.get(ctx, productionDataPath, token)
	if err != nil {
		return nil, fmt.Errorf("failed to get meter data: %w", err)
	}
	return unmarshalMeterReading(rawProductionData)
}

func unmarshalInverterData(body []byte) (*InverterData, error) {
	var data InverterData
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("failed to unmarshal Inverter data: %w", err)
	}
	return &data, nil
}

func unmarshalMeterReading(body []byte) (*MeterReading, error) {
	var data MeterReading
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("failed to unmarshal MeterReading data: %w", err)
	}
	return &data, nil
}

func unmarshalInventoryData(body []byte) (*InventoryData, error) {
	var data InventoryData
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("failed to unmarshal Inventory data: %w", err)
	}
	return &data, nil
}

// unmarshalDeviceData decodes /ivp/pdm/device_data. The response is not a pure
// map of device id to device: it also carries scalar keys at the top level
// (deviceCount, deviceDataLimit), so decoding straight into
// map[string]DeviceDataDevice fails on the first number. Decode into raw
// messages and keep only the entries that parse as a device with a name; the
// scalars and any non-object values are skipped.
func unmarshalDeviceData(body []byte) (DeviceData, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("failed to unmarshal DeviceData: %w", err)
	}
	data := make(DeviceData, len(raw))
	for key, msg := range raw {
		var device DeviceDataDevice
		if err := json.Unmarshal(msg, &device); err != nil {
			continue // scalar keys such as deviceCount and deviceDataLimit
		}
		if device.DevName == "" {
			continue // not a device entry
		}
		data[key] = device
	}
	return data, nil
}

// deviceDataBySerial indexes the newest PCU channel reading per inverter
// serial. device_data is keyed by an opaque device id, so it is re-keyed by
// serial number to match the other endpoints. Non-PCU devices (eim, nsrb) and
// PCUs without a channel are skipped.
func deviceDataBySerial(data DeviceData) map[string]DeviceDataChannel {
	lookup := make(map[string]DeviceDataChannel)
	for _, device := range data {
		if device.DevName != deviceNamePCU || len(device.Channels) == 0 {
			continue
		}
		lookup[device.SerialNum] = device.Channels[0]
	}
	return lookup
}

// applyDeviceData merges the electrical measurements from one device_data
// channel into an inverter row, converting the Envoy's milli-units to base
// units and joules to watt-hours.
func applyDeviceData(inv *domain.InverterDetails, ch DeviceDataChannel) {
	r := ch.LastReading
	inv.DCVoltage = float64(r.DCVoltageMV) / milliUnit
	inv.DCCurrent = float64(r.DCCurrentMA) / milliUnit
	inv.ACVoltage = float64(r.ACVoltageMV) / milliUnit
	inv.ACCurrent = float64(r.ACCurrentMA) / milliUnit
	inv.ACFrequency = float64(r.ACFrequencyMHz) / milliUnit
	inv.TemperatureC = r.ChannelTemp
	inv.LeadingVArs = r.LeadingVArs
	inv.LaggingVArs = r.LaggingVArs
	inv.RSSI = r.RSSI
	inv.ISSI = r.ISSI
	inv.WhToday = ch.WattHours.Today
	inv.WhYesterday = ch.WattHours.Yesterday
	inv.WhWeek = ch.WattHours.Week
	inv.WhLifetime = float64(ch.Lifetime.JoulesProduced) / joulesPerWattHour
}

type MeterReading struct {
	Production  []Production  `json:"production"`
	Consumption []Consumption `json:"consumption"`
	Storage     []Storage     `json:"storage"`
}
type Lines struct {
	WNow             float64 `json:"wNow"`
	WhLifetime       float64 `json:"whLifetime"`
	VarhLeadLifetime float64 `json:"varhLeadLifetime"`
	VarhLagLifetime  float64 `json:"varhLagLifetime"`
	VahLifetime      float64 `json:"vahLifetime"`
	RmsCurrent       float64 `json:"rmsCurrent"`
	RmsVoltage       float64 `json:"rmsVoltage"`
	ReactPwr         float64 `json:"reactPwr"`
	ApprntPwr        float64 `json:"apprntPwr"`
	PwrFactor        float64 `json:"pwrFactor"`
	WhToday          float64 `json:"whToday"`
	WhLastSevenDays  float64 `json:"whLastSevenDays"`
	VahToday         float64 `json:"vahToday"`
	VarhLeadToday    float64 `json:"varhLeadToday"`
	VarhLagToday     float64 `json:"varhLagToday"`
}
type Production struct {
	Type             string  `json:"type"`
	ActiveCount      int     `json:"activeCount"`
	ReadingTime      int     `json:"readingTime"`
	WNow             float64 `json:"wNow"`
	WhLifetime       float64 `json:"whLifetime"`
	MeasurementType  string  `json:"measurementType,omitempty"`
	VarhLeadLifetime float64 `json:"varhLeadLifetime,omitempty"`
	VarhLagLifetime  float64 `json:"varhLagLifetime,omitempty"`
	VahLifetime      float64 `json:"vahLifetime,omitempty"`
	RmsCurrent       float64 `json:"rmsCurrent,omitempty"`
	RmsVoltage       float64 `json:"rmsVoltage,omitempty"`
	ReactPwr         float64 `json:"reactPwr,omitempty"`
	ApprntPwr        float64 `json:"apprntPwr,omitempty"`
	PwrFactor        float64 `json:"pwrFactor,omitempty"`
	WhToday          float64 `json:"whToday,omitempty"`
	WhLastSevenDays  float64 `json:"whLastSevenDays,omitempty"`
	VahToday         float64 `json:"vahToday,omitempty"`
	VarhLeadToday    float64 `json:"varhLeadToday,omitempty"`
	VarhLagToday     float64 `json:"varhLagToday,omitempty"`
	Lines            []Lines `json:"lines,omitempty"`
}
type Consumption struct {
	Type             string  `json:"type"`
	ActiveCount      int     `json:"activeCount"`
	MeasurementType  string  `json:"measurementType"`
	ReadingTime      int     `json:"readingTime"`
	WNow             float64 `json:"wNow"`
	WhLifetime       float64 `json:"whLifetime"`
	VarhLeadLifetime float64 `json:"varhLeadLifetime"`
	VarhLagLifetime  float64 `json:"varhLagLifetime"`
	VahLifetime      float64 `json:"vahLifetime"`
	RmsCurrent       float64 `json:"rmsCurrent"`
	RmsVoltage       float64 `json:"rmsVoltage"`
	ReactPwr         float64 `json:"reactPwr"`
	ApprntPwr        float64 `json:"apprntPwr"`
	PwrFactor        float64 `json:"pwrFactor"`
	WhToday          float64 `json:"whToday"`
	WhLastSevenDays  float64 `json:"whLastSevenDays"`
	VahToday         float64 `json:"vahToday"`
	VarhLeadToday    float64 `json:"varhLeadToday"`
	VarhLagToday     float64 `json:"varhLagToday"`
	Lines            []Lines `json:"lines"`
}
type Storage struct {
	Type        string  `json:"type"`
	ActiveCount int     `json:"activeCount"`
	ReadingTime int     `json:"readingTime"`
	WNow        float64 `json:"wNow"`
	WhNow       float64 `json:"whNow"`
	State       string  `json:"state"`
}

type Device struct {
	PartNum        string   `json:"part_num"`
	Installed      string   `json:"installed"`
	SerialNum      string   `json:"serial_num"`
	DeviceStatus   []string `json:"device_status"`
	LastRptDate    string   `json:"last_rpt_date"`
	AdminState     int      `json:"admin_state"`
	DevType        int      `json:"dev_type"`
	CreatedDate    string   `json:"created_date"`
	ImgLoadDate    string   `json:"img_load_date"`
	ImgPnumRunning string   `json:"img_pnum_running"`
	Ptpn           string   `json:"ptpn"`
	Chaneid        int      `json:"chaneid"`
	DeviceControl  []struct {
		Gficlearset bool `json:"gficlearset"`
	} `json:"device_control"`
	Producing     bool   `json:"producing"`
	Communicating bool   `json:"communicating"`
	Provisioned   bool   `json:"provisioned"`
	Operating     bool   `json:"operating"`
	Phase         string `json:"phase"`
}

type InventoryData []struct {
	Type    string   `json:"type"`
	Devices []Device `json:"devices"`
}

type InverterData []struct {
	SerialNumber    string `json:"serialNumber"`
	LastReportDate  int    `json:"lastReportDate"`
	DevType         int    `json:"devType"`
	LastReportWatts int    `json:"lastReportWatts"`
	MaxReportWatts  int    `json:"maxReportWatts"`
}

// DeviceData is the /ivp/pdm/device_data response, a map keyed by an opaque
// device id. Only PCU (microinverter) entries carry per-panel electrical
// readings; eim and nsrb entries are ignored.
type DeviceData map[string]DeviceDataDevice

type DeviceDataDevice struct {
	DevName   string              `json:"devName"`
	SerialNum string              `json:"sn"`
	Active    bool                `json:"active"`
	Channels  []DeviceDataChannel `json:"channels"`
}

type DeviceDataChannel struct {
	ChanEid     int                   `json:"chanEid"`
	Created     int                   `json:"created"`
	WattHours   DeviceDataWattHours   `json:"wattHours"`
	Watts       DeviceDataWatts       `json:"watts"`
	LastReading DeviceDataLastReading `json:"lastReading"`
	Lifetime    DeviceDataLifetime    `json:"lifetime"`
}

type DeviceDataWattHours struct {
	Today     int `json:"today"`
	Yesterday int `json:"yesterday"`
	Week      int `json:"week"`
}

type DeviceDataWatts struct {
	Now     int `json:"now"`
	NowUsed int `json:"nowUsed"`
	Max     int `json:"max"`
}

// DeviceDataLastReading holds the most recent per-panel interval reading. The
// *MV, *MA, and *MHz fields are milli-scaled integers from the Envoy. The JSON
// tag casing is inconsistent (acVoltageINmV vs acCurrentInmA) because that is
// how the firmware spells the keys; encoding/json matches case-insensitively.
type DeviceDataLastReading struct {
	EndDate        int `json:"endDate"`
	Duration       int `json:"duration"`
	JoulesProduced int `json:"joulesProduced"`
	ACVoltageMV    int `json:"acVoltageINmV"`
	ACFrequencyMHz int `json:"acFrequencyINmHz"`
	DCVoltageMV    int `json:"dcVoltageINmV"`
	DCCurrentMA    int `json:"dcCurrentINmA"`
	ChannelTemp    int `json:"channelTemp"`
	LeadingVArs    int `json:"leadingVArs"`
	LaggingVArs    int `json:"laggingVArs"`
	ACCurrentMA    int `json:"acCurrentInmA"`
	RSSI           int `json:"rssi"`
	ISSI           int `json:"issi"`
}

type DeviceDataLifetime struct {
	CreatedTime    int   `json:"createdTime"`
	Duration       int   `json:"duration"`
	JoulesProduced int64 `json:"joulesProduced"`
}
