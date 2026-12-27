// Package config defines the application configuration, loads it from file,
// environment, and flags via viper, and validates it before startup.
package config

import (
	"fmt"
	"reflect"
	"time"

	"github.com/spf13/viper"
)

// Sink names as used in log messages, validation errors, and sink wiring.
const (
	SinkQuestDB     = "questdb"
	SinkStdout      = "stdout"
	SinkPostgres    = "postgres"
	SinkMySQL       = "mysql"
	SinkTimescaleDB = "timescaledb"
	SinkClickHouse  = "clickhouse"
	SinkTDEngine    = "tdengine"
	SinkMQTT        = "mqtt"
)

// Source names as used by the --source flag.
const (
	SourceHeat        = "heat"
	SourceGrid        = "grid"
	SourceSolar       = "solar"
	SourceVentilation = "ventilation"
)

// Heat.Reader values selecting the physical interface to the heat meter.
const (
	HeatReaderMbus       = "mbus"
	HeatReaderOptical    = "optical"
	HeatReaderOptical401 = "optical401"
)

// Grid.Reader values selecting the protocol spoken by the grid meter.
const (
	GridReaderDSMR = "dsmr"
	GridReaderSML  = "sml"
)

// Config is the top-level application configuration.
type Config struct {
	Debug         bool
	FlushInterval time.Duration
	HTTPServer    HTTPServerConfig
	Enphase       EnphaseConfig
	APsystems     APsystemsConfig
	Heat          HeatConfig
	Grid          GridConfig
	QuestDB       QuestDBConfig
	Stdout        StdoutConfig
	Postgres      PostgresConfig
	MySQL         MySQLConfig
	TimescaleDB   TimescaleDBConfig
	ClickHouse    ClickHouseConfig
	TDEngine      TDEngineConfig
	MQTT          MQTTConfig
	Ventilation   VentilationConfig
	OTEL          OTELConfig
	Profiling     ProfilingConfig
}

// StdoutConfig configures the stdout debug sink, which logs readings instead
// of persisting them. Not for production use.
type StdoutConfig struct {
	Enabled bool
}

// OTELConfig configures OpenTelemetry.
type OTELConfig struct {
	Enabled       bool
	CollectorAddr string // e.g. "localhost:4317"
	ServiceName   string
}

// ProfilingConfig configures Grafana Pyroscope continuous profiling.
type ProfilingConfig struct {
	Enabled           bool
	ServerAddr        string // e.g. "http://pyroscope:4040"
	BasicAuthUser     string
	BasicAuthPassword string
	ServiceName       string
}

// HTTPServerConfig configures the health/metrics HTTP server.
type HTTPServerConfig struct {
	Port int
	// LivenessFailureThreshold is the duration any registered health check
	// must be continuously failing before /healthz starts returning 503.
	// /readyz still flips on the first failure; /healthz only flips once
	// the failure has persisted long enough that the kubelet should
	// restart the container instead of waiting for self-recovery.
	LivenessFailureThreshold time.Duration
}

// EnphaseConfig configures the Enphase Envoy solar reader. The Envoy has no
// history to copy: Backfill exists so that validation can reject it instead of
// ignoring the key.
//
// The gateway token comes from Token, or is requested with User and Password
// and kept in TokenFile, which defaults to DefaultEnphaseTokenFile.
type EnphaseConfig struct {
	Enabled        bool
	Measurement    string
	User           string
	Password       string
	Token          string
	TokenFile      string
	Serial         string
	EnvoyURL       string
	ScrapeInterval time.Duration
	Backfill       bool
}

// APsystemsConfig configures the APsystems ECU solar reader. It is an
// alternative to Enphase: both feed the solar source, so only one can be
// enabled per process. Backfill copies the history the ECU remembers.
type APsystemsConfig struct {
	Enabled        bool
	Measurement    string
	ECUURL         string
	ScrapeInterval time.Duration
	Backfill       bool
}

// HeatConfig configures the heat meter reader. Reader selects the physical
// interface: "mbus" (default), "optical" for the Kamstrup KMP IR eye, or
// "optical401" for the pre-KMP Multical 401 and 66C IR eye. MbusAddress only
// applies to the mbus reader; Optical401 only applies to the optical401
// reader.
type HeatConfig struct {
	Enabled         bool
	Measurement     string
	Reader          string
	SerialInterface string
	MbusAddress     int
	ScrapeInterval  time.Duration
	Optical401      Optical401Config
}

// Optical401Config sets the value scaling for the optical401 reader. The
// Multical 401/66C sends plain digit fields whose unit and decimal position
// depend on the meter's CCC configuration code, so they must be configured.
// The defaults match common Dutch district heating installs: energy in GJ
// with 3 decimals, volume in m3 with 3 decimals, power in kW with 1 decimal,
// flow in l/h with 1 decimal. Verify one reading against the meter LCD.
type Optical401Config struct {
	EnergyUnit     string // GJ (default), kWh, or MWh
	EnergyDecimals int
	VolumeDecimals int
	PowerDecimals  int
	FlowDecimals   int
}

// GridConfig configures the grid meter reader. Reader selects the
// protocol: "dsmr" (default) for Dutch, Belgian, Luxembourgish, and
// Austrian P1 meters, or "sml" for German SML meters read over an IR head.
// DecryptionKey enables decryption of DLMS-encrypted P1 telegrams
// (Luxembourg Smarty, Austrian Sagemcom T210-D); empty means plaintext only.
// AuthenticationKey defaults to the fixed Luxembourg AK; Austrian users
// override it with the GAK from their grid operator. Both are 32 hex chars.
// Subdevices (Gas, Water, Thermal) only apply to the dsmr reader; SML
// meters carry no M-Bus subdevices.
type GridConfig struct {
	Enabled           bool
	Measurement       string
	Reader            string
	SerialInterface   string
	DecryptionKey     string
	AuthenticationKey string
	Gas               GasConfig
	Water             WaterConfig
	Thermal           ThermalConfig
}

// GasConfig configures storage of gas meter readings carried in the grid
// meter's P1 telegrams. Gas is not a standalone source: readings only flow
// when the grid source runs.
type GasConfig struct {
	Enabled     bool
	Measurement string
}

// WaterConfig configures storage of water meter readings carried in the grid
// meter's P1 telegrams. Water is not a standalone source: readings only flow
// when the grid source runs.
type WaterConfig struct {
	Enabled     bool
	Measurement string
}

// ThermalConfig configures storage of heat and cooling meter readings carried
// in the grid meter's P1 telegrams. Thermal is not a standalone source:
// readings only flow when the grid source runs.
type ThermalConfig struct {
	Enabled     bool
	Measurement string
}

// VentilationConfig configures the DucoBox ventilation reader.
type VentilationConfig struct {
	Enabled             bool
	MeasurementBaseName string
	ScrapeInterval      time.Duration
	HostURL             string
	Nodes               []int
}

// DefaultQuestDBMaxBufferBytes is the default size of the QuestDB write
// buffer that holds rows while the ILP connection is down. Roughly an hour of
// readings for a typical single-source deployment.
const DefaultQuestDBMaxBufferBytes = 4 << 20 // 4 MiB

// QuestDBConfig configures the QuestDB sink.
type QuestDBConfig struct {
	Enabled  bool
	Host     string
	Port     int
	HTTPPort int
	User     string
	Password string

	// MaxBufferBytes caps the memory used to hold rows while the ILP
	// connection is down. Rows are replayed when it comes back. Set to 0 to
	// drop rows during an outage instead of buffering them.
	MaxBufferBytes int
}

// PostgresConfig configures the PostgreSQL sink.
type PostgresConfig struct {
	Enabled  bool
	Host     string
	Port     int
	User     string
	Password string
	Database string
	SSLMode  string
}

// MySQLConfig configures the MySQL sink.
type MySQLConfig struct {
	Enabled  bool
	Host     string
	Port     int
	User     string
	Password string
	Database string
}

// TimescaleDBConfig configures the TimescaleDB sink.
type TimescaleDBConfig struct {
	Enabled  bool
	Host     string
	Port     int
	User     string
	Password string
	Database string
	SSLMode  string
}

// ClickHouseConfig configures the ClickHouse sink.
type ClickHouseConfig struct {
	Enabled  bool
	Host     string
	Port     int
	User     string
	Password string
	Database string
}

// MQTTConfig configures the MQTT sink, which publishes every reading to an
// MQTT broker and announces the sensors to Home Assistant via MQTT discovery.
// ClientID defaults to "meterlogger", suffixed with the --source filter when
// one is set. MQTT client IDs must be unique per broker: when several
// meterlogger processes share one broker, give each its own ClientID (or use
// the --source filter, which makes the default unique per source).
type MQTTConfig struct {
	Enabled   bool
	BrokerURL string // e.g. tcp://host:1883 or ssl://host:8883
	Username  string
	Password  string
	ClientID  string
	// TopicPrefix is the root of every state topic (default "meterlogger").
	TopicPrefix string
	// HomeAssistantDiscovery announces every sensor via retained MQTT
	// discovery config messages (default true).
	HomeAssistantDiscovery bool
	// DiscoveryPrefix is the Home Assistant discovery prefix (default
	// "homeassistant").
	DiscoveryPrefix string
	// QoS is the publish quality of service: 0 or 1 (default 1).
	QoS int
	// RetainState marks state messages as retained so subscribers see the
	// last reading immediately (default false).
	RetainState bool
}

// TDEngineConfig configures the TDEngine sink.
type TDEngineConfig struct {
	Enabled  bool
	Host     string
	Port     int
	User     string
	Password string
	Database string
}

// bindEnvKeys registers every Config key with viper so environment variables
// such as QUESTDB_ENABLED work without a config file. AutomaticEnv only
// resolves keys viper already knows about.
func bindEnvKeys() error {
	return bindStructEnvKeys(reflect.TypeFor[Config](), "")
}

func bindStructEnvKeys(t reflect.Type, prefix string) error {
	for field := range t.Fields() {
		key := field.Name
		if prefix != "" {
			key = prefix + "." + field.Name
		}
		if field.Type.Kind() == reflect.Struct {
			if err := bindStructEnvKeys(field.Type, key); err != nil {
				return err
			}
			continue
		}
		if err := viper.BindEnv(key); err != nil {
			return fmt.Errorf("bind %s: %w", key, err)
		}
	}
	return nil
}
