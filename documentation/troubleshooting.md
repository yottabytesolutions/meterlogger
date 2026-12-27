# Troubleshooting

> Related: [configuration.md](./configuration.md) · [deployment.md](./deployment.md) ·
> [observability.md](./observability.md) · [meter-types.md](./meter-types.md)

Common problems when getting MeterLogger running for the first time, and how to diagnose them.

---

## Commissioning checks

Two subcommands verify a setup before running the collector for real.

`meterlogger validate` parses the config and reports every problem at once. With `--ping` it also
connects to each enabled sink:

```sh
meterlogger validate --config config.yaml --ping
```

`meterlogger probe` performs a single read from one source and prints the result, without writing
to any sink. `--timeout` bounds the attempt:

```sh
meterlogger probe --source grid --config config.yaml --timeout 30s
```

The heat probe uses the reader selected by `Heat.Reader`. With a Kamstrup optical (IR) head:

```sh
HEAT_READER=optical HEAT_SERIALINTERFACE=/dev/ttyUSB0 meterlogger probe --source heat
```

> **Breaking change:** `probe --source solar` prints the gateway serial as `Gateway.Serial` instead
> of `EnvoySerial`.

Run both after any config or wiring change. A failing probe isolates the problem to the
source side (device, network, credentials); a failing `validate --ping` isolates it to the sink
side.

---

## Serial port permission errors (heat / grid)

Both the heat meter (M-Bus) and grid meter (DSMR P1) sources open a serial device such as
`/dev/ttyUSB0`. A typical failure looks like:

```
permission denied opening /dev/ttyUSB0
```

or, from `serial.OpenPort`, an underlying `open /dev/ttyUSB0: permission denied`.

### Running directly on a host (no container)

The serial device is normally owned by `root:dialout` (Linux) or `root:wheel` (macOS) with group
read/write permissions. Add your user to the group that owns the device:

```sh
ls -l /dev/ttyUSB0
# crw-rw---- 1 root dialout 188, 0 Jan 1 12:00 /dev/ttyUSB0

sudo usermod -aG dialout $USER
# log out and back in for the group change to take effect
```

Alternatively, install a udev rule that grants access without adding users to a group, for example
a rule matching the USB-to-serial adapter's vendor/product ID with `MODE="0666"`.

### Running in a container

The container process does not automatically see host devices. Pass the device explicitly, as
documented in [deployment.md - Docker Compose](./deployment.md#docker-compose--full-example):

```yaml
devices:
  - /dev/ttyUSB0:/dev/ttyUSB0
device_cgroup_rules:
  - 'c 188:* rmw'
```

If the container still reports permission denied, check that the container's runtime user has
access to the device node inside the container (`ls -l /dev/ttyUSB0` from inside the container).
The published image runs as a non-root user; group `188` (`dialout` major number for USB serial)
must be reachable by that user, which `device_cgroup_rules` grants at the cgroup level regardless
of in-container user/group mapping.

### Device path changes after reboot or reconnect

USB serial adapters are not guaranteed to keep the same `/dev/ttyUSBx` number across reboots or
reconnects, especially with more than one adapter attached. Use a stable path instead, for example
`/dev/serial/by-id/usb-...`, and point `Heat.SerialInterface` / `Grid.SerialInterface` at that path.

---

## Enphase Envoy authentication failures

The token for the Envoy comes from Enphase's cloud service, not from the local Envoy. See
[meter-types.md - Authentication](./meter-types.md#authentication) for the flow. A failed login
is logged once per attempt:

```
level=WARN msg="enphase login failed" error="enphase login failed with HTTP 401" attempts=1 nextAttempt=...
```

The process keeps running and repeats the login after the time in `nextAttempt`. Check, in order:

1. **`Enphase.User` / `Enphase.Password`** - these are the Enlighten cloud account credentials
   (the same login used at enlighten.enphaseenergy.com), not local Envoy credentials.
2. **`Enphase.Serial`** - the Envoy gateway serial number, printed on the device. A mismatched
   serial makes the token request at `entrez.enphaseenergy.com/tokens` fail after a successful
   login. The log then says `enphase token request failed`.
3. **`Enphase.EnvoyURL`** - must be reachable on the local network and include the scheme, e.g.
   `https://192.168.1.100`. A value without `http://` or `https://` is rejected at startup. A wrong
   or unreachable URL shows as connection errors on the `production.json` and `inventory.json`
   calls, not as a login error.

Since the Envoy uses a self-signed certificate, TLS verification is disabled for calls to
`EnvoyURL`. A failure at that stage is a network or URL problem, not a certificate problem.

A changed password or serial takes effect at the next attempt. To try at once, stop MeterLogger,
delete the file named in `Enphase.TokenFile` and start it again. Do this once, not in a loop.

`enphase token file unusable; no login is attempted` means the file or its lock could not be read
or written, for example on a full disk or with a wrong owner. The error names the path. No login
is sent until that is repaired. A token that was read before stays in use.

`enphase login failed` while the readings continue means that the refresh of the token fails. It
starts 30 days before the token expires. The log line says when the next attempt is; repair the
cause before the expiry. `Enphase.Token expires soon` means a configured token is in its last 30
days: create a new one at <https://entrez.enphaseenergy.com> and replace it in the config.

`enphase token file is locked` means another process has held the lock of the token file for over
30 seconds, for example a probe that hangs. A token that was read before stays in use. Stop the
other process.

`the system clock is before 2026` means the host has not set its clock yet. No login is sent and
a stored token stays in use. Fix the time synchronisation.

### Enphase blocks the login (HTTP 406)

Enphase blocks an address or account that logs in too often. The login then answers with HTTP 406,
or 429, and the log shows:

```
level=WARN msg="enphase login failed" error="Enphase blocks logins from this address or account (HTTP 406 on login)" attempts=3 nextAttempt=...
level=WARN msg="solar gateway unavailable; retrying next poll" error="device unavailable: Enphase blocks logins from this address or account (HTTP 406 on login); next enphase login not before ..."
```

The second line repeats on every poll and `/readyz` reports the solar gateway as unavailable. No
login is sent between the attempts. After a 406 or 429 the next attempt comes 6 hours later, then
12, then once a day. A token that has not expired stays in use meanwhile, so the readings continue.

1. Stop the solar container, so that nothing logs in while the block is lifted.
2. Reset the password of the Enlighten account, as Enphase support advises, and put the new
   password in the config.
3. Give the container a volume at `/var/lib/meterlogger`, so that a new container does not log in
   again and keeps the wait. Or create a token at <https://entrez.enphaseenergy.com> from another network and set
   `Enphase.Token`: MeterLogger then needs no login at all.
4. Start the container again.

Versions before 1.8.2 logged in at every start and on every failed poll, which keeps a block in
place. Upgrade before starting the container again.

---

## Database sink connection errors

Each SQL sink logs a specific message when the connection fails at startup, for example:

```
failed to connect to PostgreSQL
failed to connect to MySQL
failed to connect to TimescaleDB
failed to connect to ClickHouse
failed to connect to TDEngine
```

The attached error gives the underlying cause (`connection refused`, `no such host`,
`authentication failed`, etc.). Common causes:

- **Wrong host/port.** In Docker Compose, the sink's config `Host` must be the service name (e.g.
  `questdb`, `postgres`), not `localhost` - the meterlogger container and the database run as
  separate containers on the same Docker network. `localhost` from inside the meterlogger container
  refers to the meterlogger container itself.
- **Wrong credentials.** Check `User` / `Password` / `Database` against what the database container
  was started with (e.g. `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB` environment variables
  on the Postgres image).
- **Database not yet ready.** If the database container is still initializing when meterlogger
  starts, the connection attempt fails immediately - there is no built-in retry/backoff on startup.
  Use `depends_on` with a healthcheck condition in Docker Compose, or restart the meterlogger
  container (`restart: always` retries on the next crash).
- **SSL mode mismatch** (PostgreSQL / TimescaleDB only). `SSLMode` must match what the server
  requires: `disable`, `require`, or `verify-full`. See
  [configuration.md - Configuration fields per sink](./configuration.md#configuration-fields-per-sink).

For a QuestDB connection problem, note there is no explicit "failed to connect" log at startup -
QuestDB uses ILP/TCP and reports failures through `/readyz` and the write-error metrics described
below.

If QuestDB restarts while meterlogger is running, expect one `questdb: connection lost, will reconnect`
error followed by `questdb: reconnecting`, then `questdb: reconnected` with the downtime and
`questdb: replayed buffered rows` with the number of readings recovered from the write buffer. Repeated
`questdb: reconnect failed` lines mean the server is still unreachable; the retry interval grows to a
maximum of 60s. A continuous stream of `broken pipe` write errors on the same source port is the pre-1.5.3
behaviour and means the pod is running an old image.

`questdb: write buffer full, dropping oldest rows` means the outage outlasted `QuestDB.MaxBufferBytes` of
readings. From that point data is being lost and the pod will restart itself. Raise `MaxBufferBytes` if the
deployment needs to ride out longer outages, keeping in mind that it is process memory.

---

## "At least one source/sink must be enabled" startup errors

MeterLogger refuses to start under two conditions, both fatal:

```
no sinks enabled; set Enabled: true for at least one sink
no sources enabled in configuration; set Enabled: true for at least one source or use --source
```

- **No sinks enabled**: none of `QuestDB.Enabled`, `Postgres.Enabled`, `MySQL.Enabled`,
  `TimescaleDB.Enabled`, `ClickHouse.Enabled`, `TDEngine.Enabled` is `true`. Note that
  `QuestDB.Enabled` no longer defaults to `true` - every sink must be explicitly enabled. See
  [configuration.md - Enabling and disabling sinks](./configuration.md#enabling-and-disabling-sinks).
- **No sources enabled**: none of `Heat.Enabled`, `Grid.Enabled`, `Enphase.Enabled`,
  `APsystems.Enabled`, `Ventilation.Enabled` is `true`, and no `--source` flag was passed. Either set the relevant
  `Enabled: true` in the config, or pass `--source heat|grid|solar|ventilation` explicitly. Per the
  one-container-per-source model, `--source` selects which already-enabled source actually runs -
  see [deployment.md - Container isolation model](./deployment.md#container-isolation-model).

An invalid `--source` value (anything other than `heat`, `grid`, `solar`, `ventilation`) is also
fatal and logs `invalid --source value`.

---

## Confirming the collector is actually polling

Once MeterLogger starts without a fatal error, verify it is actually reading and writing data:

1. **Check `/healthz` and `/readyz`.** `/readyz` returns `503` if a configured sink is currently
   unreachable; `/healthz` only flips after sustained failure (`HTTPServer.LivenessFailureThreshold`,
   default 90s). See [observability.md - HTTP endpoints](./observability.md#http-endpoints).

   ```sh
   curl -s http://localhost:8080/readyz
   curl -s http://localhost:8080/healthz
   ```

2. **Check Prometheus metrics.** `/metrics` exposes `meterlogger_reads_total` and
   `meterlogger_last_read_timestamp_seconds` per source, and `meterlogger_writes_total` /
   `meterlogger_write_errors_total` per sink. A source that never increments `_reads_total`, or a
   `_last_read_timestamp_seconds` that stops advancing, means the read loop is stuck or the
   hardware/API is unreachable - not a sink problem. See
   [observability.md - Prometheus metrics](./observability.md#prometheus-metrics).

   ```sh
   curl -s http://localhost:8080/metrics | grep meterlogger_reads_total
   curl -s http://localhost:8080/metrics | grep meterlogger_last_read_timestamp_seconds
   ```

3. **Run with `--debug`.** Debug-level logging shows each read and store attempt. Useful when
   metrics look fine but the expected data is not appearing in the sink (e.g. wrong `Measurement`
   table name).

4. **Check container restarts.** Because each source runs in its own container, a source that
   keeps crash-looping is itself a signal that the read loop is failing fatally rather than
   producing occasional errors. See
   [observability.md - Container health as an observability signal](./observability.md#container-health-as-an-observability-signal).
