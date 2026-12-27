# Configuration

> Related: [architecture.md](./architecture.md) · [deployment.md](./deployment.md) · [meter-types.md](./meter-types.md)

MeterLogger is configured via a YAML file (default: `~/.meterlogger.yaml`) with optional overrides from environment
variables and CLI flags. [Viper](https://github.com/spf13/viper) is used for loading; keys are case-insensitive.

A ready-to-copy starting point covering every source and sink is provided at
[`config.example.yaml`](../config.example.yaml) in the repo root:

```sh
cp config.example.yaml config.yaml
# edit config.yaml, then:
meterlogger --config ./config.yaml --source grid
```

## Precedence order (highest → lowest)

1. CLI flags (`--envoy-url`, `--debug`)
2. Environment variables
3. Config file
4. Built-in defaults

---

## Enabling and disabling sources

Each source (meter type) has an `Enabled` flag. All sources with `Enabled: true` start concurrently in the same
process. At least one source must be enabled; the process exits with a fatal error if none are.

---

## Enabling and disabling sinks

Each sink (database backend) also has an `Enabled` flag. Every enabled source writes to **all** enabled sinks
simultaneously. If one sink fails for a measurement, the error is logged and the other sinks continue receiving data.

At least one sink must be enabled. The process exits with a fatal error if all sinks are disabled.

> **Breaking change:** `QuestDB.Enabled` no longer defaults to `true`. Every sink must now be explicitly enabled
> with `Enabled: true`. Old configs that rely on the implicit default will start with no sinks and exit immediately.
> Add `QuestDB: { Enabled: true }` (or the equivalent YAML block) to restore the previous behaviour.

### Supported sinks

| Config key    | Backend                      | Default port |   Auto-migration   |
|---------------|------------------------------|:------------:|:------------------:|
| `QuestDB`     | QuestDB (ILP/TCP)            |     9009     | automatic via ILP  |
| `Postgres`    | PostgreSQL                   |     5432     |        yes         |
| `MySQL`       | MySQL / MariaDB              |     3306     |        yes         |
| `TimescaleDB` | TimescaleDB (PostgreSQL ext) |     5432     |        yes         |
| `ClickHouse`  | ClickHouse                   |     9000     |        yes         |
| `TDEngine`    | TDEngine                     |     6041     |        yes         |
| `MQTT`        | MQTT broker + Home Assistant |  1883/8883   |        n/a         |
| `Stdout`      | Log output (debug only)      |      -       |        n/a         |

The `Stdout` sink logs every record instead of persisting it. Use it to inspect meter data during
setup or debugging. It is not for production.

---

## Schema management

When a SQL sink (PostgreSQL, MySQL, TimescaleDB, ClickHouse, or TDEngine) is enabled, MeterLogger automatically creates
and migrates the required tables on startup. The app must be granted schema management rights (`CREATE TABLE`, `INSERT`,
`ALTER TABLE`) on the target database.

Migration history is tracked in `meterlogger_schema_migrations` - do not drop this table.

---

## Health and metrics server

A small HTTP server exposes Kubernetes-friendly endpoints:

| Endpoint   | Purpose                                                                                                       |
|------------|---------------------------------------------------------------------------------------------------------------|
| `/healthz` | Liveness probe - 503 if any registered sink has been failing for `HTTPServer.LivenessFailureThreshold` (90s) |
| `/readyz`  | Readiness probe - 503 if any registered sink is currently down, or the solar gateway stays unavailable        |
| `/metrics` | Prometheus metrics in text exposition format                                                                  |

Port defaults to `8080`, configurable via `HTTPServer.Port`. The liveness threshold defaults to `90s`,
configurable via `HTTPServer.LivenessFailureThreshold`. See
[observability.md - Liveness detail](./observability.md#liveness-detail) for the rationale.

### Prometheus metrics

| Metric                                    | Type    | Labels           |
|-------------------------------------------|---------|------------------|
| `meterlogger_reads_total`                 | counter | `source`         |
| `meterlogger_read_errors_total`           | counter | `source`         |
| `meterlogger_writes_total`                | counter | `sink`, `source` |
| `meterlogger_write_errors_total`          | counter | `sink`, `source` |
| `meterlogger_last_read_timestamp_seconds` | gauge   | `source`         |

---

## Full annotated config file

```yaml
# Enable debug-level logging.
Debug: false

# How often to flush buffered data to QuestDB.
# Uses Go duration syntax: 5s, 1m, 500ms, etc.
FlushInterval: 10s

# ── HTTP health / metrics server ────────────────────────────
HTTPServer:
  Port: 8080                       # /healthz, /readyz, /metrics
  LivenessFailureThreshold: 90s    # /healthz flips to 503 once any sink has
                                   # been continuously unhealthy this long.
                                   # /readyz still flips on the first failure.

# ── QuestDB sink ─────────────────────────────────────────────
# Enabled defaults to false; every sink must be enabled explicitly.
QuestDB:
  Enabled: true
  Host: questdb              # hostname or IP
  Port: 9009                 # ILP (InfluxDB line protocol) TCP port
  HTTPPort: 9000             # HTTP API: deduplication keys and solar backfill
  User: admin
  Password: quest
  MaxBufferBytes: 4194304    # hold up to 4 MiB of rows in memory while QuestDB
                             # is unreachable and replay them on reconnect.
                             # 0 drops rows during an outage instead.

# ── PostgreSQL sink ──────────────────────────────────────────
# Tables are created/migrated automatically on startup.
Postgres:
  Enabled: false
  Host: localhost
  Port: 5432
  User: meterlogger
  Password: secret
  Database: meterlogger
  SSLMode: disable           # disable | require | verify-full

# ── MySQL sink ───────────────────────────────────────────────
# Tables are created/migrated automatically on startup.
MySQL:
  Enabled: false
  Host: localhost
  Port: 3306
  User: meterlogger
  Password: secret
  Database: meterlogger

# ── TimescaleDB sink ─────────────────────────────────────────
# PostgreSQL-compatible; uses the same schema as Postgres.
# Tables are created/migrated automatically on startup.
TimescaleDB:
  Enabled: false
  Host: localhost
  Port: 5432
  User: meterlogger
  Password: secret
  Database: meterlogger
  SSLMode: disable           # disable | require | verify-full

# ── ClickHouse sink ───────────────────────────────────────────
# Tables are created/migrated automatically on startup.
ClickHouse:
  Enabled: false
  Host: localhost
  Port: 9000
  User: default
  Password: ""
  Database: meterlogger

# ── TDEngine sink ─────────────────────────────────────────────
# Tables are created/migrated automatically on startup.
TDEngine:
  Enabled: false
  Host: localhost
  Port: 6041
  User: root
  Password: taosdata
  Database: meterlogger

# ── MQTT sink (Home Assistant) ───────────────────────────────
# Publishes every reading as JSON and announces the sensors to
# Home Assistant via MQTT discovery. See deployment.md, section
# "Home Assistant".
MQTT:
  Enabled: false
  BrokerURL: tcp://mosquitto:1883   # or ssl://host:8883
  Username: ""
  Password: ""
  ClientID: ""                 # default: meterlogger, plus "-<source>" with --source
  TopicPrefix: meterlogger
  HomeAssistantDiscovery: true
  DiscoveryPrefix: homeassistant
  QoS: 1                       # 0 or 1
  RetainState: false           # retain state messages so subscribers see the last reading

# ── OpenTelemetry tracing ──────────────────────────────────
# Emit traces to an OTLP/gRPC collector. Logs auto-correlate via traceID/spanID.
OTEL:
  Enabled: false
  CollectorAddr: "otel-collector:4317"  # gRPC, no TLS
  ServiceName: "meterlogger-heat"

# ── Continuous profiling (Grafana Pyroscope) ────────────────
Profiling:
  Enabled: false
  ServerAddr: "http://pyroscope:4040"
  ServiceName: "meterlogger-heat"
  BasicAuthUser: ""
  BasicAuthPassword: ""

# ── Heat meter (M-Bus over serial) ─────────────────────────
Heat:
  Enabled: true
  Measurement: heat_meter      # table name in all enabled sinks
  Reader: mbus                 # mbus (default), optical, or optical401
  SerialInterface: /dev/ttyUSB0
  MbusAddress: 1               # M-Bus device address (1 to 250), mbus reader only
  ScrapeInterval: 30s

# Alternative: Kamstrup Multical over the optical (IR) eye. The IR head is a
# USB serial device; the link runs at 1200 baud, 8 data bits, no parity,
# 2 stop bits (fixed in code). See meter-types.md for supported models.
# Heat:
#   Enabled: true
#   Measurement: heat_meter
#   Reader: optical
#   SerialInterface: /dev/ttyUSB0
#   ScrapeInterval: 30s

# Alternative: Kamstrup Multical 401 or 66C (pre-KMP) over the optical eye.
# The meter is battery powered; keep ScrapeInterval at 5m or longer to spare
# the battery. The Optical401 scaling depends on the meter's configuration
# code; the defaults fit common Dutch district heating installs. Verify one
# reading against the meter LCD and adjust the decimals if values are off by
# a factor of ten. See meter-types.md for the protocol details.
# Heat:
#   Enabled: true
#   Measurement: heat_meter
#   Reader: optical401
#   SerialInterface: /dev/ttyUSB0
#   ScrapeInterval: 5m
#   Optical401:
#     EnergyUnit: GJ             # GJ (default), kWh, or MWh
#     EnergyDecimals: 3          # raw/1000 GJ
#     VolumeDecimals: 3          # raw/1000 m3
#     PowerDecimals: 1           # raw/10 kW
#     FlowDecimals: 1            # raw/10 l/h

# ── Grid meter (DSMR P1 or SML over serial) ────────────────
Grid:
  Enabled: true
  Measurement: grid_meter
  # Reader selects the protocol:
  #   dsmr - Dutch/Belgian DSMR P1 meter (default)
  #   sml  - German SML meter via IR read head
  Reader: dsmr
  SerialInterface: /dev/ttyUSB1
  # No ScrapeInterval: the meter pushes data every second
  # (Luxembourg Smarty meters push every 10 seconds)

  # Only for encrypted meters (Luxembourg Smarty, Austrian Sagemcom T210-D):
  # the 32-hex-char decryption key from your grid operator. Leave unset for
  # plaintext meters (NL, BE).
  # DecryptionKey: "00000000000000000000000000000000"
  # AuthenticationKey defaults to the fixed Luxembourg AK; Austrian users
  # override it with their GAK when their operator uses one.
  # AuthenticationKey: "00112233445566778899AABBCCDDEEFF"  # gitleaks:allow public spec constant

  # Gas meter readings carried in the same P1 telegrams. Not a standalone
  # source: one process reads both power and gas from the P1 port.
  Gas:
    Enabled: false
    Measurement: gas_meter       # table name in all enabled sinks

# ── Solar (Enphase Envoy HTTP API) ─────────────────────────
Enphase:
  Enabled: false               # disable if no Enphase system is present
  Measurement: solar
  EnvoyURL: https://192.168.1.100
  User: owner@example.com
  Password: secret
  TokenFile: /var/lib/meterlogger/enphase-token.json  # default; keeps the token across restarts
  # Token: eyJ...              # replaces User, Password and TokenFile
  Serial: 122140012345         # Envoy gateway serial number
  ScrapeInterval: 5m

# ── Solar (APsystems ECU web interface) ────────────────────
# Alternative to Enphase, enable only one of the two. No login is needed. The
# ECU interface language must be English. One inverter row is written per
# channel (panel), with the serial number suffixed -A, -B, and so on.
APsystems:
  Enabled: false
  Measurement: solar
  ECUURL: http://ecu.example.lan
  ScrapeInterval: 1m # the ECU refreshes every 5 minutes; unchanged rows are skipped
  Backfill: false # copy the history the ECU remembers to QuestDB

# ── Ventilation (DucoBox HTTP API) ─────────────────────────
Ventilation:
  Enabled: false               # disable if no DucoBox is present
  MeasurementBaseName: ventilation
  ScrapeInterval: 1m
  HostURL: http://192.168.1.200:8080
  Nodes:
    - 1
    - 2
    - 3
```

---

## Environment variable mapping

Every config key can be set via an environment variable. No config file is needed; an env-only
setup works. Key rules:

- Dots replaced with underscores: `QuestDB.Host` → `QUESTDB_HOST`
- Case-insensitive match, but uppercase is conventional

Common overrides for Docker/Kubernetes deployments:

```env
QUESTDB_ENABLED=true
QUESTDB_HOST=questdb
QUESTDB_PORT=9009
QUESTDB_USER=admin
QUESTDB_PASSWORD=secret

POSTGRES_ENABLED=true
POSTGRES_HOST=postgres
POSTGRES_PORT=5432
POSTGRES_USER=meterlogger
POSTGRES_PASSWORD=secret
POSTGRES_DATABASE=meterlogger
POSTGRES_SSLMODE=require

MYSQL_ENABLED=true
MYSQL_HOST=mysql
MYSQL_PORT=3306
MYSQL_USER=meterlogger
MYSQL_PASSWORD=secret
MYSQL_DATABASE=meterlogger

TIMESCALEDB_ENABLED=true
TIMESCALEDB_HOST=timescaledb
TIMESCALEDB_PORT=5432
TIMESCALEDB_USER=meterlogger
TIMESCALEDB_PASSWORD=secret
TIMESCALEDB_DATABASE=meterlogger
TIMESCALEDB_SSLMODE=require

CLICKHOUSE_ENABLED=true
CLICKHOUSE_HOST=clickhouse
CLICKHOUSE_PORT=9000
CLICKHOUSE_USER=default
CLICKHOUSE_PASSWORD=
CLICKHOUSE_DATABASE=meterlogger

TDENGINE_ENABLED=true
TDENGINE_HOST=tdengine
TDENGINE_PORT=6041
TDENGINE_USER=root
TDENGINE_PASSWORD=taosdata
TDENGINE_DATABASE=meterlogger

MQTT_ENABLED=true
MQTT_BROKERURL=tcp://mosquitto:1883
MQTT_USERNAME=meterlogger
MQTT_PASSWORD=secret

HEAT_ENABLED=true
HEAT_READER=mbus
HEAT_SERIALINTERFACE=/dev/ttyUSB0
HEAT_MBUSADDRESS=1
HEAT_SCRAPEINTERVAL=30s

GRID_ENABLED=true
GRID_SERIALINTERFACE=/dev/ttyUSB1
GRID_GAS_ENABLED=true
GRID_GAS_MEASUREMENT=gas_meter
GRID_WATER_ENABLED=true
GRID_WATER_MEASUREMENT=water_meter
GRID_THERMAL_ENABLED=true
GRID_THERMAL_MEASUREMENT=thermal_meter

FLUSHINTERVAL=10s
HTTPSERVER_PORT=8080
```

---

## CLI flags

| Flag          | Short | Description                                                   |
|---------------|-------|---------------------------------------------------------------|
| `--config`    |       | Path to config file (overrides default `~/.meterlogger.yaml`) |
| `--envoy-url` | `-e`  | Override `Enphase.EnvoyURL` from config                       |
| `--debug`     | `-d`  | Enable debug logging                                          |
| `--source`    | `-s`  | Run only this source: `heat`, `grid`, `solar`, `ventilation`  |

---

## Configuration fields per source

> **Breaking change:** measurement names, including `Ventilation.MeasurementBaseName`, become table
> names. A name with a quote, backtick, backslash, semicolon, whitespace or control character is
> rejected at startup.

### Heat

| Key                    | Type     | Notes                               |
|------------------------|----------|-------------------------------------|
| `Heat.Enabled`         | bool     | Set `true` to activate              |
| `Heat.Reader`          | string   | `mbus` (default), `optical` (Kamstrup KMP IR eye), or `optical401` (Multical 401/66C IR eye) |
| `Heat.SerialInterface` | string   | e.g. `/dev/ttyUSB0`                 |
| `Heat.MbusAddress`     | int      | M-Bus device address, default `1`; `mbus` reader only |
| `Heat.ScrapeInterval`  | duration | How often to poll the meter         |
| `Heat.Measurement`     | string   | Table name in all enabled sinks     |

The `Heat.Optical401` keys apply to the `optical401` reader only. The Multical 401/66C sends
bare digit fields; the unit and decimal position depend on the meter's CCC configuration code
and cannot be read from the telegram. The defaults fit common Dutch district heating installs.
Calibration: verify one reading against the meter LCD and adjust the decimals if a value is
off by a factor of ten.

| Key                                | Type   | Notes                                      |
|------------------------------------|--------|--------------------------------------------|
| `Heat.Optical401.EnergyUnit`       | string | `GJ` (default), `kWh`, or `MWh`            |
| `Heat.Optical401.EnergyDecimals`   | int    | 0 to 4, default `3` (raw/1000 GJ)          |
| `Heat.Optical401.VolumeDecimals`   | int    | 0 to 4, default `3` (raw/1000 m3)          |
| `Heat.Optical401.PowerDecimals`    | int    | 0 to 4, default `1` (raw/10 kW)            |
| `Heat.Optical401.FlowDecimals`     | int    | 0 to 4, default `1` (raw/10 l/h)           |

### Grid

| Key                      | Type   | Notes                                                        |
|--------------------------|--------|--------------------------------------------------------------|
| `Grid.Enabled`           | bool   | Set `true` to activate                                       |
| `Grid.Reader`            | string | `dsmr` (default) or `sml`, see below                         |
| `Grid.SerialInterface`   | string | e.g. `/dev/ttyUSB1`                                          |
| `Grid.Measurement`       | string | Table name in all enabled sinks                              |
| `Grid.DecryptionKey`     | string | 32 hex chars. Enables decryption of encrypted DLMS telegrams (Luxembourg, Austria); dsmr reader only. Empty (default) reads plaintext only |
| `Grid.AuthenticationKey` | string | 32 hex chars. Default `00112233445566778899AABBCCDDEEFF`, the fixed Luxembourg AK. Austrian users set their GAK |

#### Grid.Reader

The grid source speaks two protocols:

- `dsmr` (default): DSMR P1 meters over a USB-to-P1 cable: the Netherlands,
  Belgium (Fluvius eMUCS), Luxembourg (Smarty, encrypted), and the Austrian
  DSOs using the same Sagemcom construction.
- `sml`: German SML meters over an IR read head at 9600 baud 8N1. See
  [meter-types.md](./meter-types.md#grid-meter-sml) for supported meters.

```yaml
Grid:
  Enabled: true
  Reader: sml
  Measurement: grid_meter
  SerialInterface: /dev/ttyUSB1
```

Field availability with `sml` depends on the meter's state. A meter in factory state sends only the
import energy total (1-0:1.8.0), which lands in `usage_counter1`; every other column stays zero.
After entering the meter PIN (from your grid operator) on the meter and enabling the extended info
mode (InF), most meters also send active power, per-phase values, and the export registers. The
reader works in both states. DSMR-only fields (brownouts, voltage spikes) always stay zero.

The subdevice sections (`Grid.Gas`, `Grid.Water`, `Grid.Thermal`) require the `dsmr` reader; SML
meters have no M-Bus subdevices. Enabling them with `sml` is a validation error.

#### Encrypted meters (Luxembourg, Austria)

Luxembourgish Smarty meters and Austrian Sagemcom T210-D meters push AES-GCM
encrypted DLMS frames instead of plaintext telegrams. Set `Grid.DecryptionKey`
to the 16-byte key (32 hex characters) for your meter:

- **Luxembourg**: request the key from your DSO (Creos and the other Smarty
  operators hand it out to the registered customer, via their customer portal
  or support desk). Leave `Grid.AuthenticationKey` at its default; all Smarty
  meters share the fixed AK.
- **Austria (EVN, Energienetze Steiermark)**: request the key through your
  grid operator's customer portal (EVN calls it the key for the
  Kundenschnittstelle). If your operator also hands out a global
  authentication key (GAK), set it as `Grid.AuthenticationKey`.

Without a configured key the reader fails fast on the first encrypted frame
with a message telling you to request the key. Belgian meters need no
configuration at all: the Fluvius telegram dialect is detected automatically.

#### Grid.Gas

Many Dutch installations have the gas meter attached to the electricity meter over M-Bus. The gas
readings then arrive on the P1 port, inside the same telegrams the grid source already reads. Set
`Grid.Gas.Enabled: true` to store them.

This is **not** a standalone source. One process reads both power and gas from the P1 port; there is
no `--source gas` value and no separate serial connection. Gas readings only flow when the grid
source runs (via `Grid.Enabled: true` or `--source grid`).

| Key                    | Type   | Default     | Notes                           |
|------------------------|--------|-------------|---------------------------------|
| `Grid.Gas.Enabled`     | bool   | `false`     | Set `true` to store gas readings |
| `Grid.Gas.Measurement` | string | `gas_meter` | Table name in all enabled sinks |

```yaml
Grid:
  Enabled: true
  Measurement: grid_meter
  SerialInterface: /dev/ttyUSB1
  Gas:
    Enabled: true
    Measurement: gas_meter
```

The gas meter updates its value every 5 minutes (DSMR 5) or hourly (DSMR 4 and older), while the
telegram repeats the last capture far more often. A row is stored only when the meter reports a new
capture, so expect one row per 5 minutes or per hour, not one per second. See
[data-model.md](./data-model.md#gas_meter-configurable-name) for the table layout and
[meter-types.md](./meter-types.md#m-bus-subdevices-gas-water-thermal) for the protocol details.

#### Grid.Water

Water meters can be attached to the electricity meter over M-Bus, exactly like gas. This is common
in Belgium, where Fluvius links the water meter to the digital electricity meter. Set
`Grid.Water.Enabled: true` to store the readings. Like gas, water rides on the grid source: the readings
only flow when the grid source (the DSMR P1 reader) runs, and there is no `--source water` value.

| Key                      | Type   | Default       | Notes                              |
|--------------------------|--------|---------------|------------------------------------|
| `Grid.Water.Enabled`     | bool   | `false`       | Set `true` to store water readings |
| `Grid.Water.Measurement` | string | `water_meter` | Table name in all enabled sinks    |

Both cold water (device type `7`) and warm water (device type `6`) meters are stored; the
`device_type` column tells them apart. The reading must be reported in m3.

#### Grid.Thermal

Heat and cooling meters (district heating) can also sit on the P1 M-Bus channels. This is rare in
practice. Set `Grid.Thermal.Enabled: true` to store them. Like gas, thermal rides on the grid
source: the readings only flow when the grid source (the DSMR P1 reader) runs, and there
is no `--source thermal` value.

| Key                        | Type   | Default         | Notes                                |
|----------------------------|--------|-----------------|--------------------------------------|
| `Grid.Thermal.Enabled`     | bool   | `false`         | Set `true` to store thermal readings |
| `Grid.Thermal.Measurement` | string | `thermal_meter` | Table name in all enabled sinks      |

Device types `4` (heat), `10` and `11` (cooling) and `12` (combined heat/cool) are stored; the
`device_type` column tells them apart. The reading must be reported in GJ; readings with any other
unit are skipped with a warning.

```yaml
Grid:
  Enabled: true
  Measurement: grid_meter
  SerialInterface: /dev/ttyUSB1
  Water:
    Enabled: true
    Measurement: water_meter
  Thermal:
    Enabled: true
    Measurement: thermal_meter
```

Water and thermal readings are stored once per meter-supplied capture time, exactly like gas.
See [data-model.md](./data-model.md#water_meter-configurable-name) for the table layouts and
[meter-types.md](./meter-types.md#m-bus-subdevices-gas-water-thermal) for the protocol details.

### Solar (Enphase)

| Key                      | Type     | Notes                                                             |
|--------------------------|----------|-------------------------------------------------------------------|
| `Enphase.Enabled`        | bool     | Set `true` to activate                                            |
| `Enphase.EnvoyURL`       | string   | Full base URL including scheme                                    |
| `Enphase.User`           | string   | Enlighten cloud account email. Not needed with `Token`            |
| `Enphase.Password`       | string   | Enlighten cloud account password. Not needed with `Token`         |
| `Enphase.TokenFile`      | string   | Default `/var/lib/meterlogger/enphase-token.json`. Not with `Token` |
| `Enphase.Token`          | string   | Gateway token from Entrez. Enphase is then never contacted        |
| `Enphase.Serial`         | string   | Envoy gateway serial (printed on device)                          |
| `Enphase.ScrapeInterval` | duration | 5m is a sensible default                                          |
| `Enphase.Measurement`    | string   | Table name in all enabled sinks                                   |

The Envoy accepts requests with a token only. There are two ways to supply it.

- **`User` and `Password`.** MeterLogger logs in at Enphase, requests the token and keeps it in
  `TokenFile`. The token of an owner account was observed to be valid for 180 days. A new one is
  requested 30 days before the old one expires, so that there is time to repair a login that
  fails. A token that lives shorter than 120 days, such as the 12 hour token of an installer
  account, is replaced in the last quarter of its lifetime. A new token is also requested when the
  Envoy rejects the old one. The old token stays in use until a login brings a new one.
- **`Token`.** Create a token at <https://entrez.enphaseenergy.com> and put it in the config or in
  the `ENPHASE_TOKEN` environment variable. MeterLogger then never contacts Enphase and uses no
  token file. Nothing replaces this token. In its last 30 days a warning with the expiry date is
  logged at startup and then once a day. An expired token stops
  the start, and one that expires while running terminates the process after five polls. While
  the Envoy rejects the token, MeterLogger keeps polling and `/readyz` reports the gateway as
  unavailable. Remove `User` and `Password` when you use `Token`: a token that gets lost or emptied
  then fails validation instead of selecting the login.

> **Breaking change:** with `User` and `Password` the token file is always used. MeterLogger
> writes the file at startup and does not start when that fails. The Docker image and the systemd
> unit provide `/var/lib/meterlogger`. On other hosts, create that directory for the user
> MeterLogger runs as, or set `Enphase.TokenFile`. An existing systemd unit needs
> `StateDirectory=meterlogger`, see [deployment.md](./deployment.md#systemd).
> `meterlogger validate` does not check the token file. `meterlogger probe --source solar` does.

`TokenFile` holds the token and the login backoff as JSON, with mode `0600`. It is replaced by a
rename, so mount its directory into a container, not the file itself. The file belongs to one
gateway: with another `Serial` it is replaced. Every read and change takes a lock on
`<TokenFile>.lock`, so processes that share the file, such as a probe next to the service, share
the token and the waits and never log in at the same moment. The directory must be on a
filesystem that supports `flock`: a local disk and most volume types do, some network filesystems
do not. See
[deployment.md](./deployment.md#enphase-token-file) for containers.

Enphase blocks an address that logs in too often, so logins are spaced.

- After a login the next one waits 1 minute, doubling with every further login up to 24 hours.
- After HTTP 406 or 429, the answer of Enphase to a blocked address, the wait is 6 hours, then 12,
  then 24. A later `Retry-After` from Enphase extends any wait.
- The count is cleared when a login has proven good: the Envoy has not rejected its token for 24
  hours, or until its refresh is due for a token that lives shorter, but at least 3 hours.
- A refresh that keeps failing follows the same waits. The old token stays in use until it expires.
- A login whose first request found no connection, as in an internet outage, is not counted and is
  repeated after 5 minutes. A failure later in the login counts.
- While the system clock is before 2026, no login is sent and the stored waits are left alone. A
  host without a clock battery starts in 1970 and would otherwise forget them.

The process keeps running meanwhile. Without a usable token `/readyz` reports the solar gateway as
unavailable.

> **Breaking change:** an enabled solar gateway is now validated at startup. `Enphase.EnvoyURL` must
> be an http or https URL with a host, so a bare `192.168.1.50` is rejected. `Enphase.Measurement`
> and a positive `Enphase.ScrapeInterval` are required. `Enphase.Backfill: true` is rejected, because
> the Envoy has no history to copy.

### Solar (APsystems)

An alternative to Enphase for the `solar` source. Enabling both is a configuration error.

| Key                        | Type     | Default | Notes                                       |
|----------------------------|----------|---------|---------------------------------------------|
| `APsystems.Enabled`        | bool     | `false` | Set `true` to activate                      |
| `APsystems.ECUURL`         | string   |         | Base URL of the ECU, with `http://` or `https://` |
| `APsystems.ScrapeInterval` | duration | `1m`    | The ECU itself refreshes every 5 minutes    |
| `APsystems.Measurement`    | string   | `solar` | Table name in all enabled sinks             |
| `APsystems.Backfill`       | bool     | `false` | Copy the history of the ECU to QuestDB      |

An ECU that uses DHCP does not send a hostname. Reserve an address for it in the DHCP server, with a
name if the server supports that, so `ECUURL` stays valid.

With `Backfill` on, every day the ECU remembers and QuestDB lacks is copied at startup and every
night at 01:00. The live readings continue meanwhile. The first run reads one day at a time and can
take hours; it continues where it stopped after a restart. It uses the QuestDB HTTP API with
`QuestDB.User` and `QuestDB.Password`, and writes `<Measurement>_power`,
`<Measurement>_energy_daily` and `<Measurement>_backfill_failures`. See
[data-model.md](./data-model.md#solar-history-tables-apsystems-backfill) for their columns. The first
run creates the tables, so a QuestDB outage at startup does not stop the live readings.

Gaps are not fetched forever. A day for which the ECU has no data is stored as such and never read
again. What happens to a day that cannot be copied depends on the cause:

- The ECU returned unusable data for the day, for example duplicate sample times or samples outside
  the day. This is a failed attempt. The day is tried at most once per calendar day, and not anymore
  after 7 failed attempts. Truncate `<Measurement>_backfill_failures` to try those days again.
- The ECU did not answer for the day, or not with JSON. The day is read again in the same run. If that
  fails too while the ECU still answers for another day, it is a failed attempt as well.
- The ECU does not answer for any day. Nothing counts as a failed attempt, and the next run starts 10
  minutes later.
- Any other error, for example a 404 on a history page or a failing QuestDB, ends the run until
  the next night at 01:00.

The power samples have gaps when the ECU could not reach the inverters, while the daily production
includes that energy. Use the daily table for energy. The ECU has no history per inverter.

### Ventilation (DucoBox)

| Key                               | Type     | Notes                                  |
|-----------------------------------|----------|----------------------------------------|
| `Ventilation.Enabled`             | bool     | Set `true` to activate                 |
| `Ventilation.HostURL`             | string   | DucoBox HTTP base URL                  |
| `Ventilation.Nodes`               | []int    | Node IDs to poll (see DucoBox web UI)  |
| `Ventilation.ScrapeInterval`      | duration | How often to poll                      |
| `Ventilation.MeasurementBaseName` | string   | Prefix for tables in all enabled sinks |

---

## Configuration fields per sink

### QuestDB

| Key                      | Type   | Default   | Notes                                                  |
|--------------------------|--------|-----------|--------------------------------------------------------|
| `QuestDB.Enabled`        | bool   | `false`   | Must be set explicitly                                 |
| `QuestDB.Host`           | string |           | Hostname or IP                                         |
| `QuestDB.Port`           | int    | 9009      | ILP TCP port                                           |
| `QuestDB.HTTPPort`       | int    | 9000      | HTTP API port: deduplication keys and solar backfill   |
| `QuestDB.User`           | string |           |                                                        |
| `QuestDB.Password`       | string |           |                                                        |
| `QuestDB.MaxBufferBytes` | int    | `4194304` | Write buffer held during an outage; `0` disables it    |

The write buffer holds rows that QuestDB has not confirmed, so an outage does not lose data.
See [observability.md - QuestDB connection loss](./observability.md#questdb-connection-loss)
for what happens when it fills up.

### PostgreSQL

| Key                 | Type   | Default   | Notes                               |
|---------------------|--------|-----------|-------------------------------------|
| `Postgres.Enabled`  | bool   | `false`   |                                     |
| `Postgres.Host`     | string |           |                                     |
| `Postgres.Port`     | int    | 5432      |                                     |
| `Postgres.User`     | string |           |                                     |
| `Postgres.Password` | string |           |                                     |
| `Postgres.Database` | string |           |                                     |
| `Postgres.SSLMode`  | string | `disable` | `disable`, `require`, `verify-full` |

### MySQL

| Key              | Type   | Default | Notes |
|------------------|--------|---------|-------|
| `MySQL.Enabled`  | bool   | `false` |       |
| `MySQL.Host`     | string |         |       |
| `MySQL.Port`     | int    | 3306    |       |
| `MySQL.User`     | string |         |       |
| `MySQL.Password` | string |         |       |
| `MySQL.Database` | string |         |       |

### TimescaleDB

| Key                    | Type   | Default   | Notes                               |
|------------------------|--------|-----------|-------------------------------------|
| `TimescaleDB.Enabled`  | bool   | `false`   |                                     |
| `TimescaleDB.Host`     | string |           |                                     |
| `TimescaleDB.Port`     | int    | 5432      |                                     |
| `TimescaleDB.User`     | string |           |                                     |
| `TimescaleDB.Password` | string |           |                                     |
| `TimescaleDB.Database` | string |           |                                     |
| `TimescaleDB.SSLMode`  | string | `disable` | `disable`, `require`, `verify-full` |

### ClickHouse

| Key                   | Type   | Default   | Notes |
|-----------------------|--------|-----------|-------|
| `ClickHouse.Enabled`  | bool   | `false`   |       |
| `ClickHouse.Host`     | string |           |       |
| `ClickHouse.Port`     | int    | 9000      |       |
| `ClickHouse.User`     | string | `default` |       |
| `ClickHouse.Password` | string |           |       |
| `ClickHouse.Database` | string |           |       |

### TDEngine

| Key                 | Type   | Default    | Notes         |
|---------------------|--------|------------|---------------|
| `TDEngine.Enabled`  | bool   | `false`    |               |
| `TDEngine.Host`     | string |            |               |
| `TDEngine.Port`     | int    | 6041       | REST API port |
| `TDEngine.User`     | string | `root`     |               |
| `TDEngine.Password` | string | `taosdata` |               |
| `TDEngine.Database` | string |            |               |

### MQTT

Publishes every reading as a flat JSON message and announces the sensors to Home Assistant via
[MQTT discovery](https://www.home-assistant.io/integrations/mqtt/#mqtt-discovery). See
[deployment.md - Home Assistant](./deployment.md#home-assistant) for what shows up in Home
Assistant, broker requirements, and a Mosquitto compose snippet.

| Key                           | Type   | Default         | Notes                                                    |
|-------------------------------|--------|-----------------|----------------------------------------------------------|
| `MQTT.Enabled`                | bool   | `false`         |                                                          |
| `MQTT.BrokerURL`              | string |                 | `tcp://host:1883` or `ssl://host:8883`; required         |
| `MQTT.Username`               | string |                 | Optional broker credentials                              |
| `MQTT.Password`               | string |                 |                                                          |
| `MQTT.ClientID`               | string | `meterlogger`   | With `--source`, defaults to `meterlogger-<source>`      |
| `MQTT.TopicPrefix`            | string | `meterlogger`   | Root of every state topic                                |
| `MQTT.HomeAssistantDiscovery` | bool   | `true`          | Publish retained discovery configs                       |
| `MQTT.DiscoveryPrefix`        | string | `homeassistant` | Must match the discovery prefix in Home Assistant        |
| `MQTT.QoS`                    | int    | `1`             | `0` or `1`                                               |
| `MQTT.RetainState`            | bool   | `false`         | Retain state messages                                    |

MQTT client IDs must be unique per broker. One meterlogger process uses one client. When several
processes share a broker (the one-container-per-source model), give each its own `ClientID`, or
rely on the `--source` filter, which makes the default id unique per source.

State topics: `<TopicPrefix>/<Measurement>` per source (for example `meterlogger/grid_meter`).
The DucoBox uses the same table split as the database sinks: `<prefix>/<base>_box_general`,
`<prefix>/<base>_node/<node_id>`, `<prefix>/<base>_box_node/<node_id>`, and
`<prefix>/<base>_valve/<node_id>`. Solar microinverters publish on
`<prefix>/<measurement>_inverters/<inverter_serial>`. The sink availability topic is
`<prefix>/status` (`online`/`offline`, retained, backed by an MQTT last will).

Field names in the JSON payloads match the SQL sink column names. Heat energy additionally gets
derived `energy_kwh` and `volume_m3` fields: Home Assistant's Energy dashboard works in kWh, so
the joule counter is converted (1 kWh = 3.6 MJ) and the kWh field is the one announced via
discovery. The `energy_gj` field is still published for consumers that prefer GJ.

### Stdout (debug)

| Key              | Type | Default | Notes                                          |
|------------------|------|---------|------------------------------------------------|
| `Stdout.Enabled` | bool | `false` | Logs records instead of persisting them        |

Debug sink. Not for production.

---

## Observability configuration

### OTEL (OpenTelemetry tracing)

Enables distributed tracing via OTLP/gRPC. Traces are emitted for each read+store cycle. When a span is active,
`traceID` and `spanID` are automatically added to every structured log line, enabling log-to-trace correlation in
Grafana, Jaeger, or any compatible backend.

| Key                  | Type   | Default | Notes                                           |
|----------------------|--------|---------|-------------------------------------------------|
| `OTEL.Enabled`       | bool   | `false` | Set `true` to enable tracing export             |
| `OTEL.CollectorAddr` | string |         | gRPC endpoint, e.g. `otel-collector:4317`       |
| `OTEL.ServiceName`   | string |         | Service name in traces, e.g. `meterlogger-heat` |

Config file:

```yaml
OTEL:
  Enabled: true
  CollectorAddr: "otel-collector:4317"
  ServiceName: "meterlogger-heat"
```

Environment variables:

```env
OTEL_ENABLED=true
OTEL_COLLECTORADDR=otel-collector:4317
OTEL_SERVICENAME=meterlogger-heat
```

### Profiling (Grafana Pyroscope)

Enables continuous profiling via the Grafana Pyroscope Go SDK. Pushes CPU, allocation, goroutine, mutex, and block
profiles. The SDK is pure Go and works with the scratch Docker image without changes.

| Key                           | Type   | Default | Notes                                              |
|-------------------------------|--------|---------|----------------------------------------------------|
| `Profiling.Enabled`           | bool   | `false` | Set `true` to enable profiling export              |
| `Profiling.ServerAddr`        | string |         | Pyroscope server URL, e.g. `http://pyroscope:4040` |
| `Profiling.ServiceName`       | string |         | Application name in Pyroscope                      |
| `Profiling.BasicAuthUser`     | string |         | Leave empty if no auth required                    |
| `Profiling.BasicAuthPassword` | string |         | Leave empty if no auth required                    |

Config file:

```yaml
Profiling:
  Enabled: true
  ServerAddr: "http://pyroscope:4040"
  ServiceName: "meterlogger-heat"
  BasicAuthUser: ""
  BasicAuthPassword: ""
```

Environment variables:

```env
PROFILING_ENABLED=true
PROFILING_SERVERADDR=http://pyroscope:4040
PROFILING_SERVICENAME=meterlogger-heat
```
