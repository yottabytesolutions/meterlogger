package schemastore

// Schema versions after the first, which creates the tables. Every sink that
// keeps a ledger numbers its migrations the same way. The key versions put the
// time and device in the key of the tables.
const (
	// GridDemandVersion adds the Belgian peak demand columns.
	GridDemandVersion = 2
	// SolarInverterVersion adds the per-panel electrical columns sourced from
	// /ivp/pdm/device_data.
	SolarInverterVersion = 2

	HeatKeyVersion      = 2
	GridKeyVersion      = 3
	SubdeviceKeyVersion = 2
	SolarKeyVersion     = 3
	DucoKeyVersion      = 2
)

// Columns that identify a row.
const (
	ColumnTime           = "ts"
	ColumnEnvoySerial    = "envoy_serial"
	ColumnRFHomeID       = "rf_home_id"
	ColumnSerialNo       = "serial_no"
	ColumnNodeID         = "node_id"
	ColumnInverterSerial = "inverter_serial"
)
