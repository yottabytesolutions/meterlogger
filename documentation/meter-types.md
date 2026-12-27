# Meter types

>
Related: [configuration.md](./configuration.md) · [data-model.md](./data-model.md) · [architecture.md](./architecture.md)

This document covers each supported meter type: the physical protocol, how data flows through the code, and anything
non-obvious about the implementation.

---

## Heat meter (M-Bus)

### Hardware

The heat meter communicates over [M-Bus](https://m-bus.com/) (Meter-Bus, EN 13757). The physical connection is a
USB-to-M-Bus converter (e.g. based on the Relay W-Bus or similar). The converter appears as a USB serial device on the
host.

Serial settings (fixed in code):

| Parameter    | Value  |
|--------------|--------|
| Baud rate    | 9600   |
| Parity       | Even   |
| Stop bits    | 1      |
| Read timeout | 300 ms |

### Read flow

```mermaid
sequenceDiagram
    participant S as HeatMeterLoggingService
    participant R as serialmbus.Reader
    participant P as serial port
    participant G as gombus
    participant C as converters

    loop every ScrapeInterval
        S ->> R: ReadHeatTelegram()
        R ->> P: write ShortFrame UD2 (0x5B, addr 0x01)
        Note over R, P: wait up to 10 s
        P -->> R: LongFrame response (≤2048 bytes)
        R ->> G: ParseUsingGombus(response)
        G -->> R: DecodedFrame
        R ->> C: GombusToDomain(frame)
        C -->> R: HeatTelegram
        R -->> S: HeatTelegram
        S ->> S: StoreHeatTelegram(ctx, telegram)
    end
```

### M-Bus frame format

**Short frame (request):**

```mermaid
block-beta
    columns 5
    a["0x10\nStart"]:1
    b["C\nControl"]:1
    c["A\nAddress"]:1
    d["CS\nChecksum"]:1
    e["0x16\nStop"]:1
```

**Long frame (response):**

```mermaid
block-beta
    columns 9
    a["0x68\nStart"]:1
    b["L\nLength"]:1
    c["L\nLength×2"]:1
    d["0x68\nStart×2"]:1
    e["C\nControl"]:1
    f["A\nAddress"]:1
    g["CI\nCtrl info"]:1
    h["DATA\n(variable)"]:1
    i["CS\nChecksum"]:1
    j["0x16\nStop"]:1
```

### Initialisation

On startup, the reader sends an init frame (Control=0x40, Address=0xFD - the broadcast address) and waits 300 ms. An EOF
error on init is tolerated; other errors are fatal. `Reader.ResetPort()` can reopen and reinitialise the serial port for
error recovery.

### Data record mapping

The converter (`converters/gombus.go`) searches the M-Bus data records by unit type and measurement function:

| Unit type | Function      | HeatTelegram field    |
|-----------|---------------|-----------------------|
| 15        | Instantaneous | Joules (total energy) |
| 23        | Instantaneous | VolumeCm3             |
| 35        | Instantaneous | SecondsCounter        |
| 47        | Instantaneous | ActualPower           |
| 47        | Maximum       | MaxPower              |
| 63        | Instantaneous | ActualFlow            |
| 63        | Maximum       | MaxFlow               |
| 91        | Instantaneous | Tforward (°C)         |
| 95        | Instantaneous | Treturn (°C)          |
| 99        | Instantaneous | Tdiff (°C)            |

`MeterId` is formatted as `"{Manufacturer} ({DeviceType})"` using values from the M-Bus slave information header.

### Optical interface (Kamstrup Multical)

As an alternative to M-Bus, Kamstrup Multical heat meters can be read through their optical (IR) eye with
`Heat.Reader: optical` (`internal/adapters/source/kamstrup/`). An IR read head clipped onto the meter's optical port
appears as a USB serial device on the host.

The reader speaks the Kamstrup KMP protocol and supports the KMP generation: Multical 402, 403, 601, 602, 603, 801,
and 803. The pre-KMP MC 66C and MC 401 speak a different, simpler optical protocol and are handled by the separate
`optical401` reader described below.

Serial settings (fixed in code):

| Parameter | Value |
|-----------|-------|
| Baud rate | 1200  |
| Data bits | 8     |
| Parity    | None  |
| Stop bits | 2     |

Each scrape performs one KMP request/response exchange per value: `GetSerialNo` and `GetType` (cached after the first
success), then the common heat meter registers: 60 (energy E1), 68 (volume V1), 86/87/89 (t1, t2, t1-t2), 74 (flow),
80 (power), 124 (max flow), 128 (max power), and 1004 (hour counter). Each exchange has a 2 s timeout and up to 3
attempts. Values are converted from the unit code the meter reports (kWh/GJ, l/m3, kW, and so on) to the same
canonical units the M-Bus path stores; an unknown unit code fails the read rather than misinterpreting the value. A
register the meter does not provide is logged once and its field stays 0. `MeterId` is `"Kamstrup (type <code>)"` with
the raw KMP type code.

Notes:

- `MaxFlow` and `MaxPower` are the meter's **this-year** maxima: they count since the meter's target date, unlike the
  running maxima some M-Bus meters report.
- This path is validated against the KMP protocol specification and synthesized frames, not yet against a physical
  meter.

### Optical interface (Multical 401 and 66C)

The pre-KMP Multical 401 and 66C, common in Dutch district heating, are read with `Heat.Reader: optical401`
(`internal/adapters/source/multical401/`). The same kind of IR read head is used, but the protocol differs from KMP
in two ways: it is plain ASCII instead of binary frames, and the link is asymmetric. The request goes out at
**300 baud** and the response comes back at **1200 baud** on the same open port, both with 7 data bits, even parity,
2 stop bits (fixed in code). The reader switches the port's baud rate after each request and flushes stale input
before reading.

Each scrape sends the 3-byte request `/#1` (no terminator). The meter answers 0.3 to 2 s later with one fixed
telegram: ten fields of exactly seven decimal digits, separated by single spaces, terminated by CR. The fields are
energy, volume, operating hours, t1, t2, t1-t2, current power, current flow, peak power (this year), and an info
code. Temperatures are always hundredths of a degree; the scaling of the other fields depends on the meter's CCC
configuration code and is set via the `Heat.Optical401` config keys (see
[configuration.md](./configuration.md)). Any malformed response triggers a retry; up to 3 attempts are made with 5 s
between them, the minimum repeat interval Kamstrup specifies.

The serial number is fetched once at startup with `/#2` (first field of the response, the customer number). If the
meter ignores that request, a warning is logged and the serial stays empty; some field units only answer `/#1`.
`MeterId` is fixed to `"Kamstrup Multical 401/66C (optical)"`.

Notes:

- A nonzero info code is logged as a warning; the reading is still stored.
- `MaxFlow` is always 0: this optical telegram carries a peak power field but no flow maximum.
- The meter is battery powered and every poll costs battery life. Keep `Heat.ScrapeInterval` at 5 minutes or longer.

---

## Grid meter (DSMR P1)

### Hardware

Dutch, Belgian, Luxembourgish, and Austrian smart meters expose a P1 port that pushes a telegram every second
(every 10 seconds in Luxembourg). The port uses an RJ-11 connector at 115200
baud. A USB-to-serial cable with an RJ-11 adapter is required.

Serial settings (fixed in code):

| Parameter | Value  |
|-----------|--------|
| Baud rate | 115200 |
| Parity    | None   |
| Stop bits | 1      |

### Read flow

```mermaid
sequenceDiagram
    participant S as GridLoggingService
    participant R as GridReader (goroutine)
    participant P as serial port (P1)
    participant Ch as ResultChannel
    S ->> R: go ReadGridTelegrams()
    loop every ~1 s (meter-driven)
        P -->> R: push telegram line
        Note over R: collect lines "/" → "!"
        R ->> R: validateCRC16()
        R ->> R: parseTelegram()
        R ->> Ch: GridTelegram
    end
    loop main select
        Ch -->> S: GridTelegram
        S ->> S: StoreGridTelegram(ctx, telegram)
    end
```

### Telegram format

P1 telegrams are text-based with OBIS codes:

```
/MSN5\MSN-MSN-MSN

0-0:1.0.0(200101120000W)
1-0:1.8.1(001234.567*kWh)
1-0:1.8.2(002345.678*kWh)
1-0:2.8.1(000100.001*kWh)
1-0:2.8.2(000200.002*kWh)
1-0:1.7.0(0001.500*kW)
...
!A1B2
```

The `!` line contains the CRC16 checksum (hex). The reader validates the checksum before parsing.

### Unit conversions

Power values in the P1 telegram are in kW; they are converted to W (×1000) before storing. All other values are stored
as-is.

Timestamps use the `Europe/Amsterdam` timezone.

### CRC validation

The reader computes CRC16-CCITT over the full message (from `/` to and including `!`) and compares it against the
4-character hex value that follows `!`.

### M-Bus subdevices (gas, water, thermal)

DSMR meters can carry up to four subdevices (gas, water, thermal) attached to the electricity meter over M-Bus. Their
readings appear as extra OBIS lines in the same P1 telegram, on channels 1 to 4:

```
0-1:24.1.0(003)
0-1:96.1.0(4730303339303031393336393930363139)
0-1:24.2.1(200101120000W)(00123.456*m3)
```

Key points:

- **Channels are assigned by installation order**, not by medium. The gas meter can sit on any channel.
- **Detection is by device type, never by channel.** `0-n:24.1.0` carries the EN 13757-3 medium code. Routing:

  | Device type | Medium                    | Stored when              | Unit |
  |------------:|---------------------------|--------------------------|------|
  | `2`         | Slave e-meter             | Never (see below)        | -    |
  | `3`         | Gas                       | `Grid.Gas.Enabled`       | m3   |
  | `4`         | Heat                      | `Grid.Thermal.Enabled`   | GJ   |
  | `6`         | Warm water                | `Grid.Water.Enabled`     | m3   |
  | `7`         | Water                     | `Grid.Water.Enabled`     | m3   |
  | `10`        | Cooling (outlet)          | `Grid.Thermal.Enabled`   | GJ   |
  | `11`        | Cooling (inlet)           | `Grid.Thermal.Enabled`   | GJ   |
  | `12`        | Heat and cooling combined | `Grid.Thermal.Enabled`   | GJ   |

  A reading with a unit other than the expected one is skipped with a warning. Any other device
  type, and any device whose storage is not enabled, is skipped with one log line per channel.
- **Slave e-meters are excluded.** A slave electricity meter (device type `2`) publishes only a
  kWh total on the master's telegram; read the slave meter from its own P1 port instead of the
  master's M-Bus lines.
- **Supported telegram formats:** DSMR 2.2+ through DSMR 5. DSMR 5 meters capture a new subdevice value every
  5 minutes; DSMR 4 and older capture hourly. The telegram repeats the last capture every second, so readings are
  stored once per meter-supplied capture time.
- **Water on P1 is common in Belgium**, where Fluvius links the water meter to the digital electricity meter.
  Thermal subdevices are rare in practice.

There is no separate gas, water, or thermal source or serial connection. Enabling `Grid.Gas`, `Grid.Water`, or
`Grid.Thermal` makes the grid source store the subdevice lines it already receives. See
[configuration.md](./configuration.md#gridgas) for the config keys and
[data-model.md](./data-model.md#gasreading) for the stored fields.

### Belgium (Fluvius eMUCS)

Belgian meters use the same transport (115200 8N1, same CRC) and are detected automatically; nothing needs to be
configured. Dialect differences handled by the reader:

- The protocol version is on `0-0:96.1.4` instead of `1-3:0.2.8`.
- Peak demand fields for the capaciteitstarief are parsed and stored: current average demand (`1-0:1.4.0`) and the
  running month's maximum with its capture time (`1-0:1.6.0`). The 13-month history (`0-0:98.1.0`) is parsed
  defensively and ignored; Fluvius meters emit garbage timestamps in it for empty months.
- Phase currents carry decimals (`000.27*A`); they are rounded to whole amperes.
- Gas subdevices publish on `0-n:24.2.3` instead of `24.2.1`. **The Belgian gas volume is not temperature
  corrected**; the DSO applies the correction in billing. Keep that in mind when comparing stored volumes against
  invoices.
- Water meters (device type `007`) publish on `24.2.1`; they are stored when `Grid.Water.Enabled` is set and
  otherwise skipped with a one-time log line, like on Dutch meters.
- Subdevice equipment ids are on `0-n:96.1.1` instead of `0-n:96.1.0`; both are accepted.

### Luxembourg (Smarty) and Austria (Sagemcom T210-D)

Luxembourgish Smarty meters and Austrian Sagemcom T210-D meters (deployed by EVN and Energienetze Steiermark) push
AES-128-GCM encrypted DLMS frames over the same P1 port, one frame per 10 seconds in Luxembourg. Each frame starts
with a `0xDB` tag and carries a system title, frame counter, ciphertext, and a 12-byte GCM tag. The reader detects the
frame type per frame, decrypts with `Grid.DecryptionKey` and `Grid.AuthenticationKey`, and feeds the plaintext through
the normal telegram path including CRC validation. A frame that fails authentication is dropped with a warning and the
reader resynchronises on the next frame.

The decrypted telegrams publish energy totals only (`1-0:1.8.0`/`2.8.0`, no tariff registers); the totals are stored
in the tariff-1 counters with the tariff-2 counters at zero. The equipment id falls back to `0-0:42.0.0` when
`0-0:96.1.1` is absent.

**Not covered:** Wiener Netze meters push raw DLMS/COSEM APDUs without the DSMR text layer. That format is a
different protocol, not a dialect, and this reader does not support it.

---

## Grid meter (SML)

Selected with `Grid.Reader: sml`. German smart meters ("moderne Messeinrichtung") speak SML (Smart Message Language,
BSI TR-03109-1) instead of DSMR. The meter pushes a binary SML file every one to five seconds through an optical
(IR) interface; no request or wakeup is sent.

### Hardware

An IR read head (TTL or USB, e.g. the common Hichi/Volkszaehler heads) placed on the meter's optical port. The head
appears as a USB serial device.

Serial settings (fixed in code):

| Parameter | Value |
|-----------|-------|
| Baud rate | 9600  |
| Data bits | 8     |
| Parity    | None  |
| Stop bits | 1     |

### Supported meters

Tested against the SML dialects of: EMH eHZ and mMe4.0, ISKRA MT681, EasyMeter Q3A/Q3B, eBZ DD3 (SM variant), and
Holley DTZ541. The Holley DTZ541 firmware computes the frame CRC with the wrong parameters (Kermit instead of X-25);
the reader accepts both and logs once which variant the meter uses.

Not supported: meters that emit plain ASCII D0/IEC 62056-21 output instead of SML, such as the EasyMeter Q3D and the
eBZ DD3 OD variant. Those need a different reader.

### Frame and parsing

An SML transport frame is `1B1B1B1B 01010101`, the payload, up to three `00` fill bytes, and `1B1B1B1B 1A <fill>
<crc16>`. The reader validates the CRC, then scans the payload for OBIS value-list entries instead of building a full
SML tree. Recognized registers: energy counters (1.8.0/1/2, 2.8.0/1/2, Wh), total and per-phase active power (16.7.0,
36/56/76.7.0 and 21/41/61.7.0, signed W), voltages, currents, server ID, and manufacturer. Unknown entries are
ignored. Energy is converted from Wh to kWh so the stored columns match the DSMR reader.

Signed power maps by sign: positive fills the usage column, negative magnitude fills the output column. A meter
without tariff registers gets its 1.8.0 total stored in `usage_counter1`. The telegram timestamp is the receive
time; SML value timestamps are usually absent.

### Meter PIN and reduced telegrams

Meters leave the factory in a restricted mode: the SML file then contains little more than the import energy total.
The grid operator supplies a PIN; after entering it on the meter (via the optical button) and enabling the extended
info mode (InF), the meter also sends active power and per-phase values. The reader handles both modes and never
errors on absent optional registers. DSMR-only fields (brownouts, voltage spikes, M-Bus subdevices) stay zero;
`Grid.Gas` cannot be combined with the SML reader.

---

## Solar meter (Enphase Envoy)

### Hardware

The [Enphase Envoy](https://enphase.com/homeowners/products/envoy) is a gateway device that communicates with individual
micro-inverters. It exposes a local HTTP API that this adapter queries. The Envoy must be on the same LAN as the host
running MeterLogger.

### Authentication

The Envoy accepts requests with a JWT only. With `Enphase.Token` the token comes from the
configuration and Enphase is never contacted. Otherwise it is requested from the Enphase cloud:

```mermaid
sequenceDiagram
    participant R as EnvoyReader
    participant E as enlighten.enphaseenergy.com
    participant T as entrez.enphaseenergy.com
    R ->> E: POST /login/login.json {email, password}
    E -->> R: session_id
    R ->> T: POST /tokens {session_id, serial_num, username}
    T -->> R: JWT token string
    Note over R: kept in Enphase.TokenFile
```

The token is used until 30 days before it expires, or its last quarter if it lives shorter than
120 days, or until the Envoy answers with
HTTP 401. Only then does the reader log in again, and the old token stays in use until the login
succeeds. Enphase blocks an address that logs in too often, so logins are at least 1 minute
apart, doubling up to 24 hours, and 6 hours after a blocked login. Redirects of the login are not followed. See
[configuration.md](./configuration.md#solar-enphase) for the keys.

The Envoy's TLS certificate is self-signed; TLS verification is disabled in the HTTP client.

### API endpoints used

| Endpoint                           | Purpose                                                   |
|------------------------------------|-----------------------------------------------------------|
| `GET /production.json?details=1`   | Current production watts, lifetime Wh, active panel count |
| `GET /inventory.json`              | Device inventory - used for per-inverter phase assignment |
| `GET /api/v1/production/inverters` | Per-inverter last reported watts, peak watts, timestamps  |

### Data combination

The three API responses are combined into a single `SolarData`:

- `ProductionWh`, `Watt`, `PanelCount` come from `/production.json` (first `Production` entry with type `eim`)
- `Inverters` list is built from `/api/v1/production/inverters` cross-referenced with `/inventory.json` for phase and
  status information

### Read flow

```mermaid
sequenceDiagram
    participant S as SolarLoggingService
    participant R as EnvoyReader
    participant Envoy as Envoy (local LAN)

    loop every ScrapeInterval
        S ->> R: ReadSolarData()
        R ->> R: tokens.Token()
        R ->> Envoy: GET /production.json?details=1
        Envoy -->> R: production watts, lifetime Wh, panel count
        R ->> Envoy: GET /inventory.json
        Envoy -->> R: device inventory (phase assignments)
        R ->> Envoy: GET /api/v1/production/inverters
        Envoy -->> R: per-inverter watts & timestamps
        R -->> S: SolarData
        S ->> S: StoreSolarData(ctx, data)
    end
```

---

## Solar meter (APsystems ECU)

The ECU collects data from APsystems microinverters. This adapter scrapes its local web interface,
which needs no login. Verified on an ECU-3 with software V4.1 and dual-channel YC500 inverters.
Models without this web interface are not supported.

| Page                          | Values                                                          |
|-------------------------------|-----------------------------------------------------------------|
| `GET /index.php/home`         | ECU ID, lifetime kWh, system power, inverters online, time zone |
| `GET /index.php/realtimedata` | Power, AC voltage, frequency, temperature, report time          |

- Only these two read-only pages are requested.
- The interface language must be English. In another language the read fails with an error that says so.
- Each inverter channel becomes one inverter row, with serial number `<inverter>-A`, `<inverter>-B`
  and channel ID 1, 2. A numeric suffix (`-1`, `-2`) is accepted too. An inverter ID without a
  suffix is channel 1. Frequency, temperature and report time are shared by the channels.
- Report times are converted using the time zone configured on the ECU.
- `PanelCount` holds the number of inverters online in the last cycle.
- The ECU does not report DC values, energy counters, peak power, reactive power or signal strength
  per inverter. Those columns stay zero, and MQTT discovery does not announce sensors for them.
- Channels without a report are skipped. After dark the table is empty, so no inverter rows are written.
- While the ECU is unreachable or restarting (connection errors, timeouts, 5xx responses), polling continues.
  A page that cannot be parsed counts as a permanent failure: the process exits after 5 in a row.

---

## Ventilation (DucoBox)

### Hardware

The [DucoBox](https://www.duco.eu/) is a residential heat recovery ventilation unit with a local HTTP API (no
authentication required). Nodes are the individual room units (CO₂ sensors, humidity sensors, valve units) connected to
the box.

### API endpoints used

| Endpoint                     | Purpose                                                      |
|------------------------------|--------------------------------------------------------------|
| `GET /boxinfoget`            | Box status: fan speeds, pressures, temperatures, calibration |
| `GET /nodeinfoget?node={id}` | Per-node status - device type determines returned fields     |

### Node type dispatch

The DucoBox returns the same JSON structure for all node types, but the meaningful fields differ by `DevType`. The
adapter handles this by first unmarshalling into `BaseDucoNodeStatus` to read `DevType`, then re-unmarshalling into the
appropriate struct:

| `DevType` | Go type                  | Description                                                    |
|-----------|--------------------------|----------------------------------------------------------------|
| `BOX`     | `DucoNodeBoxStatus`      | Central unit node with CO₂, temp, humidity, target/actual flow |
| `VLV`     | `DucoNodeBoxValveStatus` | Valve unit with target/actual position                         |
| `UCCO2`   | `DucoRFSensorStatus`     | Wireless CO₂ sensor                                            |
| `UCRH`    | `DucoRFSensorStatus`     | Wireless humidity sensor                                       |

Nodes with unknown device types cause an error but the service tolerates up to 20 consecutive errors before shutting
down.

### Sensor value correction

Some firmware versions of UCRH and UCCO2 nodes return CO₂ and humidity values in the wrong fields. The
`ValidateAndFix()` method corrects this:

```go
// UCRH: humidity sensor reporting CO2 value in Co2 field, Rh=0
if node.DevType == "UCRH" && node.Co2 > 0 && node.Rh == 0 {
node.Rh, node.Co2 = node.Co2, 0
}
// UCCO2: CO2 sensor reporting humidity in Rh field, Co2=0
if node.DevType == "UCCO2" && node.Rh > 0 && node.Co2 == 0 {
node.Co2, node.Rh = node.Rh, 0
}
```

### Error tolerance

The `DucoLoggingService` uses a `maxErrorCount` constant (20) to tolerate transient failures. The error counter resets
on a successful read. Errors from nodes that return `"UNKN"` as their type are silently ignored (they do not increment
the counter).

### Read flow

```mermaid
sequenceDiagram
    participant S as DucoLoggingService
    participant R as DucoReader
    participant Box as DucoBox (local LAN)

    loop every ScrapeInterval
        S ->> R: ReadBoxStatus(ctx)
        R ->> Box: GET /boxinfoget
        Box -->> R: DucoBoxStatus JSON
        R -->> S: DucoBoxStatus
        S ->> S: StoreBoxStatus(ctx, status)

        loop for each node ID in config
            S ->> R: ReadNodeStatus(ctx, nodeID)
            R ->> Box: GET /nodeinfoget?node={id}
            Box -->> R: node JSON
            R ->> R: ParseDucoNodeStatus() - dispatch by DevType
            R -->> S: DucoNodeBoxStatus | DucoRFSensorStatus | DucoNodeBoxValveStatus
            S ->> S: StoreNodeData(ctx, nodeData)
        end
    end
```

The `DucoReader` keeps a persistent `*http.Client` with keep-alive enabled so
repeated polls reuse the same TCP connection and do not re-resolve DNS on
every fetch.
