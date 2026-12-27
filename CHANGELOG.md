# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

## [1.8.2] - 2026-12-27

### Fixed
- The Enphase reader no longer logs in at Enphase on every start and on every failed poll, which
  made Enphase block the address (HTTP 406 on the login). Logins are at least 1 minute apart,
  doubling up to 24 hours, and a `Retry-After` from Enphase is honoured. After HTTP 406 or 429 the
  next login waits 6 hours, then 12, then 24. The count is cleared when a login has proven good for
  24 hours, or until the refresh of a shorter token. A login whose first request found no
  connection is not counted and is repeated after 5 minutes. No login is sent while the system
  clock is before 2026. A login problem no longer terminates the process: it keeps polling and
  `/readyz` reports the gateway as unavailable.
- A token that the Envoy rejects with HTTP 401 is replaced by a new one, and stays in use until the
  login succeeds. A 401 used to terminate the process after five polls.
- The token is refreshed 30 days before it expires instead of in the last hour, and a failed
  refresh keeps the current token in use until it expires. An owner token was observed to live 180
  days. A token that lives shorter than 120 days is refreshed in the last quarter of its lifetime.
- The Enphase login does not follow redirects, which would send the password again.
- Errors of the Enphase login no longer quote the response body.

### Added
- `Enphase.TokenFile` keeps the gateway token and the login backoff across restarts, so a restart
  does not log in at Enphase. Default `/var/lib/meterlogger/enphase-token.json`. Processes that
  share the file take a lock on it and never log in at the same moment.
- `Enphase.Token` takes a token created at entrez.enphaseenergy.com. With it Enphase is never
  contacted, and `Enphase.User` and `Enphase.Password` are optional. In the last 30 days of the
  token a warning is logged at startup and once a day.
- The Docker image contains `/var/lib/meterlogger`, owned by the image user (uid 100, gid 102).
  The systemd unit sets `StateDirectory=meterlogger`.

### Changed
- **Breaking change:** an Enphase source with `User` and `Password` writes its token file at
  startup and does not start when that fails. Hosts without `/var/lib/meterlogger`, such as a bare
  binary or a systemd unit from an earlier release, must create the directory for the service
  user, add `StateDirectory=meterlogger`, or set `Enphase.TokenFile`. A container with a read-only
  root filesystem needs a volume at `/var/lib/meterlogger`. Kubernetes needs a volume there in any
  case: it creates a new container at every restart, so without one the token and the login waits
  are lost each time. An `emptyDir` survives container restarts, a PersistentVolumeClaim also the
  replacement of the pod.

## [1.8.1] - 2026-12-27

### Fixed
- `APsystems.Backfill` no longer reads a day every 10 minutes forever if the ECU never gives a
  readable answer for it, and such days no longer block older ones. The day is given up after 7
  failed attempts, like a day with unusable data. An outage of the ECU still counts against no day.

## [1.8.0] - 2026-12-27

### Added
- APsystems ECU support for the `solar` source: system power, lifetime production and
  per-channel power, AC voltage, frequency and temperature, read from the ECU's local web
  interface. Verified on an ECU-3 with software V4.1. Configure it in the new `APsystems`
  section; it replaces `Enphase` in a process, the two cannot be combined.
- `APsystems.Backfill` copies the history an ECU remembers to QuestDB: power every five
  minutes and production per day, at startup and every night. It uses the QuestDB HTTP API on
  the new `QuestDB.HTTPPort`, with the credentials of the `QuestDB` section. Off by default.
  Only a day for which the ECU returned unusable data counts as a failed attempt, and is given up
  after 7. A day the ECU did not answer for is retried 10 minutes later. The first run creates the
  history tables, so a QuestDB outage does not stop the live readings.
- `/readyz` reports not ready after 5 polls in a row in which the solar gateway was unavailable.
  `/healthz` stays OK, so the process is not restarted. The Docker `HEALTHCHECK` probes `/readyz`.
- Live inverter sensors in Home Assistant expire after three missed reports, so they no longer
  show their last value all night.

### Changed
- **Breaking change:** the time and device of a reading are now the key of every database table.
  At the first start, existing tables get this key: PostgreSQL, TimescaleDB and MySQL lose duplicate
  rows, and ClickHouse tables are copied once. This can take minutes for tables with many millions
  of rows. Older `grid` tables hold two hours at the same times for every end of summer time (see
  Fixed); PostgreSQL, TimescaleDB, MySQL and ClickHouse keep one of them. Stop the running container
  before the upgrade. The migration only removes rows when it finds real duplicates, and can run
  again after a failure. See "One row per reading" in `documentation/data-model.md`.
- **Breaking change:** config validation is stricter. `Enphase.EnvoyURL` must be an http or https
  URL with a host, so a bare `192.168.1.50` is rejected. An enabled Enphase source requires
  `Measurement` and a positive `ScrapeInterval`. Measurement names with a quote, backtick,
  backslash, semicolon, whitespace or control character are rejected.
- **Breaking change:** `probe --source solar` prints the gateway serial as `Gateway.Serial` instead of
  `EnvoySerial`, next to the manufacturer, model and available inverter metrics. Database
  columns, MQTT topics and MQTT payloads are unchanged.
- Upgrade Go to 1.27.5 and all Go dependencies with available releases, including
  ClickHouse v2.53.0, MySQL v1.11.0, pgx v5.14.1, paho MQTT v1.5.2, jwt v5.4.0,
  OpenTelemetry v1.48.0 and gRPC v1.86.0.
- Upgrade golangci-lint to v2.16.0.

### Security
- Go 1.27.5 and `golang.org/x/net` v0.65.0 fix the `net/http` and `mime/multipart`
  advisories GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052.

### Fixed
- Solar polling no longer terminates the process when the gateway drops connections, sends
  incomplete responses or answers with a 5xx status, for example while it restarts.
- Inverter rows of a failed store are retried on the next poll instead of being lost.
- Grid readings in the hour that repeats when summer time ends get the right time. The summer or
  winter flag of the telegram was ignored, which stored both hours at the same times.
- Storing a reading again replaces its row, so restarts and retries no longer cause duplicate
  rows. QuestDB needs version 7.3 or later, WAL tables and a reachable HTTP API
  (`QuestDB.HTTPPort`) at startup for this; without them a repeated reading still adds a row.
- Ventilation rows that waited for QuestDB to come back get the time of the reading instead of the
  time of the retry.
- The TDEngine sink works. It could not start on a new database, because text values were sent
  without quotes and an empty migration ledger was treated as an error. Doubles are written with
  full precision instead of six decimals.

## [1.7.1] - 2026-11-16

### Changed
- Upgrade gombus to v1.2.1 and Go to 1.27.4, its new minimum requirement.
- Upgrade all direct Go dependencies with available releases, including
  ClickHouse v2.51.0, MySQL v1.10.1, pgx v5.13.0, Pyroscope v1.5.0,
  Prometheus v1.25.0 and OpenTelemetry v1.47.0, plus their transitive dependencies.
  gRPC v1.85.0 includes the security update requested by Dependabot.
- Upgrade golangci-lint to v2.15.0.

### Security
- Refresh the Docker CA bundle and explicitly exclude emSign roots and Sectigo's
  AAA Certificate Services root, blocking both direct and cross-signed trust paths
  to the compromised eMudhra intermediates.
- **Breaking change:** endpoints requiring those roots need another trusted chain.
  Standalone binary users must update their host trust store separately; see
  [deployment instructions](documentation/deployment.md#docker-image).

### Fixed
- Keep solar and ventilation polling alive during temporary device network outages.
  Source timeouts no longer trigger process restart loops; readiness, read errors and
  sample freshness still expose the outage. Storage and permanent device failures
  retain fail-fast handling, and no samples are written while reads fail.

## [1.7.0] - 2026-08-24

### Changed

- Go toolchain moves to 1.27.0, from the 1.26 line. The `go` directive in `go.mod`
  is what every workflow feeds to `setup-go`, so this sets the language version and
  the standard library CI builds against. The Dockerfile builder image moves to
  `golang:1.27.0` to match.
- golangci-lint moves from v2.12.2 to v2.13.1. Its `modernize` linter flagged twelve
  issues in the test suite, all now fixed: embedded fields written through the
  promoted-field shorthand in composite literals, and one `errors.As` call replaced
  with `errors.AsType`, which the 1.27 standard library adds.
- Every GitHub Action was checked against its latest release. All were already
  pinned to the newest version by commit SHA, so none needed to move.
- CodeQL moves from default setup to a workflow in the repository. Default setup
  pins its own Go toolchain and runs the extractor with `GOTOOLCHAIN=local`, so it
  could not build a module whose `go` directive asks for 1.27.0. The workflow runs
  `setup-go` against `go.mod` first, so a future Go bump will not block code
  scanning. Same languages, same `security-extended` query suite as before.

### Known limits

- `errors.AsType` means the test suite no longer builds on Go 1.26.

## [1.6.1] - 2026-08-24

### Changed

- Go toolchain moves from 1.26.5 to 1.26.7. The `go` directive in `go.mod` is what
  every workflow feeds to `setup-go`, so CI was building against the 1.26.5 standard
  library and govulncheck failed the Security workflow on seven advisories
  (GO-2026-6218, GO-2026-6091, GO-2026-6090, GO-2026-6089, GO-2026-6088,
  GO-2026-5972, GO-2026-5026). All are fixed in 1.26.6. The Dockerfile builder image
  moves to `golang:1.26.7` to match.
- Dependencies updated: ClickHouse/clickhouse-go v2.48.0, grafana/pyroscope-go v1.4.2,
  grpc-gateway v2.30.0, klauspost/compress v1.19.2, pierrec/lz4 v4.1.29,
  golang.org/x/net v0.58.0, golang.org/x/text v0.41.0, google.golang.org/grpc v1.83.1,
  google.golang.org/protobuf v1.36.12, and the genproto googleapis modules.
- `docker/setup-buildx-action` pinned to v4.3.0.

## [1.6.0] - 2026-08-11

### Added

- The QuestDB sink holds readings in memory while the connection is down and
  replays them when it comes back, so a QuestDB restart no longer leaves a gap
  in the data. Rows are held until a flush confirms them: the ILP client keeps
  written rows in its own buffer until the next flush and discards them when
  that flush fails, which is where the readings were being lost.
  `QuestDB.MaxBufferBytes` caps the buffer at 4 MiB by default. Past the cap
  the oldest rows are evicted and the store call starts failing, which the
  service escalates to a process exit, so the pod crash-loops instead of
  growing until the kernel kills it. Set it to 0 for the previous
  drop-on-disconnect behaviour.
- `/healthz` no longer restarts a pod whose sink is recovering in place. A
  health checker can implement the new `healthserver.Degrader` interface to
  report that it is failing but holding data, and the liveness threshold skips
  it. `/readyz` still goes red immediately. Without this the liveness probe
  would restart the pod after 90s and throw away the buffer that is holding
  the readings. Probe responses carry a `degraded` field.

### Known limits

- ILP over TCP has no server acknowledgement. The last flush before a socket
  error is reported as successful even though QuestDB never stored those rows,
  so they cannot be replayed. The buffer covers everything from the first
  reported failure onwards.

## [1.5.3] - 2026-08-11

### Fixed

- The QuestDB sink never reconnected after the server closed the ILP/TCP
  connection. A QuestDB restart left every later flush failing with
  `broken pipe` on the same dead socket, forever, on the same source port. The
  process stayed healthy, nothing crashed, and the only symptom was a table
  that quietly stopped growing until someone restarted the pod. The sink now
  closes the dead sender and redials with exponential backoff, from 1s up to
  60s. Rows written while the connection is down are dropped and counted, and
  the count plus the total downtime is logged on the reconnect.
- The QuestDB health check could report healthy while the sink was dead. It
  reported the outcome of the most recent flush, and a flush with an empty
  buffer writes no bytes, so it always succeeded even on a closed socket. Any
  tick that buffered no rows reset the failure state, which kept `/readyz`
  green and stopped `/healthz` from ever crossing its threshold. The check now
  tracks the connection state and reports unhealthy after five consecutive
  failed writes or flushes.
- The MQTT sink blocked for the full 10s store timeout on every reading while
  the broker was down. With QoS above 0, paho leaves the publish token pending
  during a reconnect instead of failing it, which stalled the source feeding
  the sink. With QoS 0 it was worse: paho completed the token successfully and
  dropped the message, so a lost Home Assistant discovery config was never
  retried. Publishing now fails fast when the broker connection is not open,
  and a single publish is bounded at 2s.

### Changed

- QuestDB writers no longer reach into the shared line sender directly. All row
  building goes through `DBClient.Write`, which serialises access and can swap
  the sender on reconnect. Internal change, no configuration impact.

## [1.5.2] - 2026-08-02

### Fixed

- Per-inverter electrical fields (added in 1.5.0) landed as zeros. The
  `/ivp/pdm/device_data` response mixes scalar keys (`deviceCount`,
  `deviceDataLimit`) in at the top level alongside the device entries, so
  decoding into `map[string]DeviceDataDevice` failed on the first number and the
  reader fell back to empty electrical fields. The decoder now reads the body as
  raw messages and keeps only the entries that parse as a device, skipping the
  scalars and non-device values. Verified live against the gateway: all panels
  report DC/AC voltage and current, frequency, temperature, and energy again.
- A service that hit its consecutive-error threshold terminated the process with
  SIGTERM, which the normal shutdown path handled and exited 0, making a fatal
  condition look like a clean stop to Kubernetes and alerting. The process now
  exits non-zero when a service terminates on an unrecoverable error.

## [1.5.1] - 2026-08-02

### Fixed

- Per-inverter rows are no longer written repeatedly between microinverter
  reports. Panels report over powerline roughly every five minutes, staggered,
  so a poll interval shorter than that previously stored many identical
  `<measurement>_inverters` rows per panel (same report time, same values). The
  solar service now stores exactly one row per panel per new report, keyed on
  the panel report time, regardless of poll rate. The gateway aggregate is
  unchanged and still stored on every poll. State is in memory and resets on
  restart, so the first poll after a restart writes each panel's current report
  once even if unchanged.

## [1.5.0] - 2026-08-02

### Added

- Per-inverter electrical data from the Enphase Envoy `/ivp/pdm/device_data`
  endpoint, merged into the `<measurement>_inverters` rows: DC and AC voltage
  and current, AC frequency, panel temperature, leading and lagging reactive
  power, energy counters (today, yesterday, week, lifetime), and powerline
  link quality (RSSI, ISSI). Milli-units from the Envoy are converted to base
  units (V, A, Hz) and joules to watt-hours. Owner credentials suffice; no
  installer token is required. The joined device status is now also stored in
  the SQL sinks, not only QuestDB. New columns are added automatically by solar
  schema migration v2. A `device_data` fetch failure degrades gracefully: the
  gateway aggregate and per-panel watts still collect, with zero electrical
  fields, so older firmware without the endpoint keeps working.

## [1.4.0] - 2026-08-02

### Fixed

- QuestDB heat power and maximum power were stored three orders of magnitude
  too small: the writer still divided by the milliwatt units of the M-Bus
  library used before the gombus migration. Existing QuestDB heat history
  shows a step change at this release.

### Added

- Belgian (Fluvius eMUCS) grid meter support: version line on `0-0:96.1.4`,
  gas subdevices on `0-n:24.2.3` (volume not temperature corrected), decimal
  phase currents, and peak demand (capaciteitstarief) fields stored in three
  new grid columns: `avg_demand`, `max_demand_month`, `max_demand_month_at`
  (grid schema migration v2, added automatically).
- Water and thermal meter readings from the grid meter's P1 port
  (`Grid.Water.Enabled`, `Grid.Thermal.Enabled`), alongside the existing gas
  support. Water meters (device types 6 and 7, common on Belgian Fluvius
  installs) store to `Grid.Water.Measurement` (default `water_meter`);
  heat and cooling meters (device types 4, 10, 11, 12) store to
  `Grid.Thermal.Measurement` (default `thermal_meter`). Readings are
  deduplicated on the meter-supplied capture time, exactly like gas. Slave
  e-meters (device type 2) are never stored from the master's telegram: read
  them from their own P1 port.
- Encrypted DLMS telegram support for Luxembourgish Smarty and Austrian
  Sagemcom T210-D meters (EVN, Energienetze Steiermark) via
  `Grid.DecryptionKey` and `Grid.AuthenticationKey`. Frames are AES-128-GCM
  decrypted and fed through the normal telegram path. Telegrams with energy
  totals only (`1.8.0`/`2.8.0`) and the `0-0:42.0.0` equipment id are
  accepted. Wiener Netze raw DLMS push is not supported.
- SML reader for German electricity meters (EMH eHZ and mMe4.0, ISKRA
  MT681, EasyMeter Q3A/Q3B, eBZ DD3 SM variant, Holley DTZ541) over an IR
  read head, selected with `Grid.Reader: sml` (default stays `dsmr`).
  Accepts both the standard X-25 frame CRC and the Holley Kermit variant.
  Works with factory-state meters that send only the energy total.
- MQTT sink (`MQTT.Enabled`) that publishes every reading as flat JSON on
  `<TopicPrefix>/<measurement>` and announces all sensors to Home Assistant
  via retained MQTT discovery messages: one device per meter, correct
  device/state classes and units, availability via a last-will status topic.
  Grid, gas, and solar sensors slot straight into the Home Assistant Energy
  dashboard; heat energy is published in kWh (converted from joules) for the
  same reason. Water and thermal subdevice readings are announced too. See documentation/deployment.md, section "Home Assistant".


## [1.3.0] - 2026-08-01

### Added

- Optical (IR eye) reader for Kamstrup Multical heat meters via the KMP
  protocol, selected with `Heat.Reader: optical` (default stays `mbus`).
  Supports the KMP generation (Multical 402, 403, 601, 602, 603, 801, 803).
- Optical reader for the pre-KMP Kamstrup Multical 401 and 66C, selected
  with `Heat.Reader: optical401`. Sends the ASCII poll at 300 baud and reads
  the fixed ten-field telegram at 1200 baud. Value scaling is configurable
  via the `Heat.Optical401` keys; defaults fit common Dutch district heating
  installs.
- Gas meter readings from the grid meter's P1 port (`Grid.Gas.Enabled`). The
  gas meter is attached to the electricity meter over M-Bus; the grid source
  stores its readings to a separate table (`Grid.Gas.Measurement`, default
  `gas_meter`), deduplicated on the meter-supplied capture time.
- Systemd template unit and setup recipe for running sources without
  containers (`deploy/systemd/`).

## [1.2.0] - 2026-08-01

### Fixed

- The MySQL ventilation sink failed its schema migration because the node
  table has a column named `show`, a reserved word. All generated SQL now
  quotes column identifiers per dialect.
- The ClickHouse solar and ventilation sinks silently lost data: the driver
  supports one prepared batch per transaction, so flushes spanning several
  tables dropped every batch after the first. Each table now flushes in its
  own transaction. Both bugs were caught by the new integration tests.

### Added

- `meterlogger validate` checks the configuration and exits nonzero on problems;
  `--ping` also connects to every enabled sink and reports per-sink health.
- `meterlogger probe --source <name>` takes a single reading from one source and
  prints it as JSON, for commissioning and hardware checks.
- Kubernetes deployment example in `deploy/kubernetes.yaml` with probe wiring
  and serial device access notes.
- Weekly govulncheck scan and an integration test suite that runs the SQL and
  ClickHouse sinks against real databases in CI.
- CI enforces the 80 percent coverage floor.

### Changed

- Release notes are generated from this changelog; tagging a version without a
  changelog entry fails the release.
- Agent instructions moved from CLAUDE.md to AGENTS.md.

## [1.1.1] - 2026-07-31

### Fixed

- `Heat.MbusAddress` defaults to `1`, the address the reader always polled
  before it became configurable, so configs without the key keep working.

## [1.1.0] - 2026-07-31

### Fixed

- The heat reader now polls the configured `Heat.MbusAddress` instead of always
  polling address 1.
- ClickHouse no longer loses buffered rows when a flush fails or the process
  stops; batches are re-queued and flushed on close.
- A serial stream ending (EOF) on the grid meter now restarts the container
  instead of leaving a healthy-looking process with no data flow.
- One failing sink no longer kills the ventilation service immediately; all
  services tolerate transient errors the same way.
- Undecodable meter values (BCD filler) surface as errors instead of zeros.
- Database writes carry a timeout so a hung connection cannot stall a service.
- Passwords with special characters work in every sink connection string.

### Changed

- The Enphase cloud login verifies TLS certificates. Local Envoy requests still
  accept the device's self-signed certificate.
- M-Bus reads use the gombus client with incremental frame reassembly; readings
  arrive about ten seconds sooner per cycle.
- `Heat.MbusAddress` must be 1 to 250; other values fail at startup.
- The four SQL sinks share one implementation; schema migrations and table
  layouts are unchanged.
- Environment variables can configure every key without a config file, for
  example `QUESTDB_ENABLED=true`.
- `meterlogger --version` prints the build version.

### Added

- Stdout debug sink (`Stdout.Enabled`) that logs readings instead of storing them.

## [1.0.0] - 2026-07-30

First public, open-source release.

- Reads heat meters (M-Bus/serial), grid meters (DSMR P1/serial), solar production
  (Enphase Envoy HTTP API), and ventilation data (DucoBox HTTP API).
- Stores readings to QuestDB, Postgres, MySQL, ClickHouse, TDEngine, TimescaleDB, or stdout,
  with all enabled sinks written to concurrently.
- Ports-and-adapters architecture: domain core has no IO dependencies, adapters implement
  domain interfaces for each source and sink.
- Exposes Prometheus metrics and `/healthz`/`/readyz` HTTP endpoints for liveness and readiness.
