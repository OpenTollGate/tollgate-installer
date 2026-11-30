# ESP32 serial flashing and Bitaxe configuration

Two device commands that are **not** router deploys. Neither appears in the LAN
scan, and neither is reached over SSH.

```
tollgate-installer flash-esp32   --write firmware to an ESP32 over USB serial
tollgate-installer setup-bitaxe  --point a Bitaxe at a stratum pool
```

Run either with `--help`. Both are dispatched from argv in `Main` before the web
server starts (`internal/app/device_cli.go`), using the standard `flag` package
like the rest of the binary.

## flash-esp32 — a real flash, over serial

A router is deployed over SSH. An ESP32 has no OpenWrt and no SSH: the only way
in is the ROM bootloader on a USB serial port, driven by [esptool]. Writing a
firmware image to a device's flash is a flash, so the command says so.

```sh
# what could this be?
tollgate-installer flash-esp32 --list-ports

# write a local merged factory image (offset 0x0)
tollgate-installer flash-esp32 --port /dev/ttyUSB0 --image ./tollgate-esp32.bin

# write a published image: a remote URL is refused without --sha256
tollgate-installer flash-esp32 --port /dev/ttyUSB0 \
    --image https://example.org/tollgate-esp32-1.0.0.bin --sha256 <64-hex>
```

Order of operations, and why:

1. **Enumerate candidate ports** (`--list-ports`). Only USB serial device nodes are
   offered — `ttyUSB*`, `ttyACM*`, and the macOS `cu.usbserial-*` /
   `cu.usbmodem*` names. On Linux the USB vendor id is read from sysfs and a port
   whose vendor is not a known USB-serial bridge (CP210x `10c4`, CH34x `1a86`,
   FTDI `0403`) or Espressif's own USB-JTAG (`303a`) is dropped. On macOS there is
   no sysfs, so ports are name-matched and reported as "name-matched only". A
   random `ttyUSB` from an LTE modem is never offered as "your ESP32".
2. **Identify the chip** with esptool's `chip-id`, and **refuse** unless the banner
   names an ESP32 variant (`ESP32`, `ESP32-S3`, `ESP32-C3`, …). esptool also speaks
   the ESP8266, which is a different chip with a different flash layout; a
   Tollgate image written over one would not boot and would need a serial recovery.
   The refusal names the chip it found and writes nothing.
3. **Write** the image at the given offset (default `0x0`, i.e. a merged factory
   image; a bare application image goes at `0x10000`).
4. **Verify** by reading the region back with `verify-flash`. A verification that
   fails is reported as `VERIFICATION FAILED`, not as a success with a caveat.

Details that are easy to get wrong:

- **esptool v4 vs v5.** The v5 release renamed the CLI from `esptool.py` to
  `esptool` and switched subcommands from underscores to dashes (`flash_id` →
  `flash-id`). The command probes for `esptool`, `esptool.py` and
  `python3 -m esptool`, reads the version banner, and spells the subcommands for
  the generation it found.
- **Not installed.** esptool is detected before anything is touched, and a missing
  one produces the exact remedy, not a crash: `pipx install esptool`, or a venv
  with `pip install esptool` (system Python is externally-managed on most current
  distros, so a bare `pip install` is refused by PEP 668).
- **Digest.** A local image is hashed and shown; `--sha256` makes a mismatch a hard
  failure before the device is touched. A remote `--image` URL is refused without
  `--sha256` — there is no published ESP32 digest in this repo to check it
  against, and unattested bytes must not reach a device's flash.
- **Confirmation.** Unless `--yes` is given, the command prints what it is about to
  write and where, and waits for Enter.

[esptool]: https://github.com/espressif/esptool

## setup-bitaxe — configuration, not a flash

A Bitaxe is an ESP32-S3 with a BM1366 ASIC. It does **not** run OpenWrt, there is
no TollGate firmware image for it, and `sysupgrade` cannot touch it. What makes it a
TollGate client is being pointed at a stratum pool with a worker name — so the
command is `setup-bitaxe`, and it writes two settings over the device's own HTTP
API.

```sh
tollgate-installer setup-bitaxe \
    --address 192.168.1.100 \
    --pool stratum+tcp://public-pool.io:21496 \
    --worker bc1q….tollgate
```

Optional: `--pool-password` (default empty; AxeOS stores `x`), `--frequency <MHz>`
and `--core-voltage <mV>` (0 = leave unchanged), `--user`/`--password` for HTTP
basic auth.

### The AxeOS API this uses

Verified against the ESP-Miner sources (the firmware that ships AxeOS), not
against a blog post:

| What | Where it was checked |
|---|---|
| `PATCH /api/system` | `main/http_server/http_server.c`, route table: `{ .uri = "/api/system", .method = HTTP_PATCH, .handler = PATCH_update_settings }` |
| `GET /api/system/info` | same route table (`GET_system_info`); body built in `main/http_server/system_api_json.c` |
| settings field names | `main/nvs_config.c`: each setting's `.rest_name` is the JSON key the PATCH reads |
| `pools` array shape (v2.15.0+) | `nvs_config.c`: `NVS_CONFIG_POOL … .rest_name = "pools"`, `TYPE_STR`, `array_size = MAX_POOLS`; `http_server.c` `validate_pool_json` requires `stratumURL`, `stratumPort`, `stratumUser` per entry and an `id` per item |
| flat keys (pre-v2.15) | `nvs_config.c` at tag `v2.13.0`/`v2.14.0`: `stratumURL`, `stratumPort`, `stratumUser`, `stratumPassword` each carry their own `.rest_name` |

The one non-obvious fact: **since v2.15.0 the flat stratum keys have no
`rest_name` at all** — a PATCH carrying only `{"stratumURL": …}` is accepted
(HTTP 200) and silently ignored, because the live setting is the `pools` array.
Before v2.15.0 there is no `pools` array and the flat keys are the settings. So the
command writes **both shapes**: the `pools` array — rebuilt from what the device
reported, so a fallback pool and unrelated settings (TLS, suggested difficulty,
coinbase decoding) survive — plus the flat legacy keys. Each firmware generation
reads the shape it knows and skips the other.

The device reports `stratumPassword` as `"*****"`, which the firmware treats as
"keep the stored password"; that sentinel is passed through untouched.

### Verify after write — the part that matters

`PATCH /api/system` answering 200 proves only that the body parsed. The command
therefore reads `GET /api/system/info` back and compares the pool URL, port, worker
(and frequency/voltage when given) against what it wrote. A disagreement is a hard
failure naming each field, its value on the device, and the value written.

`401`/`403` is reported as its own case: "the device requires a password and none
was given" with the `--user`/`--password` remedy — AxeOS also answers 401 to API
calls from outside its own private network range, so that is named too.

## Tests

`go test ./...` — 30 test functions in `device_serial_test.go` and
`device_bitaxe_test.go`, 55 with subtests. No test shells out to esptool and none
touches a device:

- a fake `commandRunner` stands in for esptool and records every argv, so the
  write/verify sequence, the refusal ordering and the v4/v5 spelling are asserted
  directly;
- a fake AxeOS is an `httptest.Server` that stores a real settings object and
  models both firmware shapes, plus a deliberately silent firmware that answers
  200 and stores nothing (the verify-after-write test);
- a fixture `/dev` + `/sys` tree exercises the port filter and sysfs vendor-id
  reading.

## What is NOT verified

**No hardware was used.** Neither command has been run against a real ESP32 or a
real Bitaxe in this change. Specifically unverified against hardware:

- the exact sysfs depth (`class/tty/<name>/device/../idVendor`) on every kernel —
  two common shapes are tried, and macOS reports no vendor id at all;
- that the `pools` array a real v2.15.0 device accepts matches the object this
  command sends field for field (only the fields it sets are asserted against the
  source; the rest are echoed back from the device's own report);
- the default 460800 baud on boards that brown out — `--baud` exists for that;
- behavior of Espressif's native USB-Serial-JTAG port under esptool's reset
  sequence for every variant.

The unit tests assert the wizard's own logic against faithful fakes. They are not
a substitute for one flash of a known-good board.
