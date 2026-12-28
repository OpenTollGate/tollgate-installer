# REPORT — ESP32 serial flashing + Bitaxe stratum configuration

## Commands added

Both are top-level subcommands of the one binary, dispatched from `argv` in
`Main` (`internal/app/main.go`) **before** `flag.Parse`, so their flags are not
consumed by the server's FlagSet:

| Command | What it does |
|---|---|
| `tollgate-installer flash-esp32` | Writes a firmware image to an ESP32 over USB serial with esptool. A real flash. |
| `tollgate-installer setup-bitaxe` | Writes the stratum pool + worker name into a Bitaxe over its AxeOS HTTP API, then verifies the readback. **Configuration, not flashing.** |

`flash-esp32` flags: `--list-ports`, `--port`, `--image` (local path or https URL),
`--sha256`, `--offset` (default `0x0`), `--baud`, `--yes`.
`setup-bitaxe` flags: `--address`, `--pool`, `--worker`, `--pool-password`,
`--frequency`, `--core-voltage`, `--user`, `--password`.

Naming: a Bitaxe is `setup-bitaxe`, never `flash-bitaxe`. A Bitaxe is an ESP32-S3 +
BM1366 that does not run OpenWrt and has no Tollgate firmware image, so `sysupgrade`
cannot touch it and this wizard has nothing to write into its flash. A unit test
(`TestSetupBitaxeIsNotCalledFlash`) pins that no `flash-bitaxe` command appears.

CLI style follows the repo: standard `flag` package, one `FlagSet` per command,
`--help` prints a usage block naming the command, errors go to stderr with exit 1.
No CLI framework was added.

## Files

- `internal/app/device_serial.go` — port enumeration + filtering, esptool discovery
  (v4/v5), chip identification + refusal, the flash/verify sequence.
- `internal/app/device_bitaxe.go` — stratum endpoint parsing, payload builder, pool
  merge, verify, AxeOS HTTP client.
- `internal/app/device_cli.go` — subcommand dispatch, the two `FlagSet`s, usage text.
- `internal/app/main.go` — added the dispatch call at the top of `Main`.
- `internal/app/device_serial_test.go`, `internal/app/device_bitaxe_test.go` — tests.
- `docs/esp32-and-bitaxe.md`, `README.md` — user-facing docs.

## AxeOS endpoint and fields — verified, and where

Checked against the **ESP-Miner source** (the firmware that ships AxeOS), not a
blog or a third-party wiki:

| Fact | Source file (bitaxeorg/ESP-Miner) |
|---|---|
| `PATCH /api/system` is the settings write | `main/http_server/http_server.c`, route table: `{ .uri = "/api/system", .method = HTTP_PATCH, .handler = PATCH_update_settings }` |
| `GET /api/system/info` is the state read | same route table (`GET_system_info`); body built in `main/http_server/system_api_json.c` |
| field names are `nvs_config.c` `.rest_name` | `main/nvs_config.c`, e.g. `NVS_CONFIG_ASIC_FREQUENCY … .rest_name = "frequency"`, `NVS_CONFIG_ASIC_VOLTAGE … "coreVoltage"` |
| **v2.15.0+**: `pools` is an array of per-pool objects (`stratumURL`, `stratumPort`, `stratumUser`, `stratumPassword`, …, plus an `id`) | `nvs_config.c` at tag `v2.15.0`: `NVS_CONFIG_POOL … .rest_name = "pools"`, `TYPE_STR`, `array_size = MAX_POOLS`; `http_server.c` `validate_pool_json` requires `stratumURL`/`stratumPort`/`stratumUser` and an `id` per item |
| **pre-v2.15**: flat `stratumURL` / `stratumPort` / `stratumUser` / `stratumPassword` | `nvs_config.c` at tags `v2.13.0` and `v2.14.0` — each carries its own `.rest_name` |
| `stratumPassword` is reported as `"*****"` and that sentinel means "keep stored password" | `system_api_json.c` (`hide password in GET response`); `http_server.c` `update_pool_nvs` (`strcmp(new_pass->valuestring, "*****") == 0 → keep old`) |
| the PATCH answers `200` even when it stores nothing | `http_server.c` `PATCH_update_settings` returns 200/empty chunk after `check_settings_and_update`; keys with no `rest_name` are never visited |
| `401` is "not in allowed network range", not only auth | `http_server.c` `rest_api_wrapper` → `is_network_allowed` → `HTTPD_401_UNAUTHORIZED` |

Consequence, and the reason the payload carries **both** shapes: at v2.15.0+ the
flat stratum keys have no `rest_name`, so `{"stratumURL": …}` alone is accepted and
ignored; before v2.15.0 there is no `pools` array and the flat keys are the
settings. The builder emits the `pools` array (rebuilt from the device's own
report, so the fallback pool and untouched settings survive) plus the flat legacy
keys.

esptool facts verified in the esptool docs/source:
- v5 renamed `esptool.py` → `esptool` and subcommands `flash_id` → `flash-id`
  (`docs/en/migration-guide.rst`).
- `chip-id`/`flash-id`, `write-flash`, `verify-flash` are the command names;
  `--port` selects the port (`docs/en/esptool/basic-commands.rst`,
  `esptool/__init__.py` command groups).
- the connect banner is `Chip is <name>` (v4) or `Detecting chip type... <name>` (v5)
  (`esptool/cmds.py`).
- `pip install esptool` is the documented install (`docs/en/index.rst`); `pipx` /
  venv given as the PEP-668-safe route.

## Tests — real counts

`go vet ./...` → clean, no output.
`go test ./... -count=1` → **ok** `internal/app` (39.9 s), **ok** `internal/i18n`.
New tests: **32 test functions** in the two new `_test.go` files (19 serial, 13
bitaxe), **57 test cases** counting subtests.

Required coverage:

- **Port filtering** — table-driven `TestFilterSerialPorts` (7 cases: Linux ttyUSB/
  ttyACM, macOS cu.usbserial/cu.usbmodem/cu.SLAB_USBtoUART/cu.wchusbserial,
  on-board ttyS/ttYAMA and tty0 dropped, unrelated USB vendor dropped, duplicates
  collapse, blank path, VID normalization). `TestSerialPortsInReadsSysfs` builds a
  fixture `/dev`+`/sys` tree with the kernel's real symlink shape and proves the
  sysfs vendor id is read and used to drop an LTE modem.
- **Payload builder** — `TestParseStratumEndpoint` (9), `TestBuildBitaxePayloadFlatFirmware`,
  `TestBuildBitaxePayloadPreservesPoolSettings`, `TestBuildBitaxePayloadRefusesMissingPrimaryPool`,
  `TestBuildBitaxePayloadRejectsEmptyWorker`, `TestBitaxeVerify` (5 cases).
- **Fake esptool** — a `commandRunner` fake records every argv; the tests assert the
  exact `write-flash` argv, that identification precedes the write, and both v4
  (underscore) and v5 (dash) spellings. No test shells out.
- **Fake AxeOS** — `httptest.Server` storing a real settings object, modelling both
  firmware shapes.
- **Refusal on a non-ESP32** — `TestFlashESP32RefusesNonESP32Chip` asserts an
  `ESP8266EX` produces an error AND zero `write-flash`/`verify-flash` calls;
  `TestFlashESP32RefusesUnknownChip` covers "connected but no chip named".
- **Verify-after-write fails loudly** — `TestSetupBitaxeFailsLoudlyWhenTheWriteDoesNotLand`:
  the fake answers 200 and stores nothing; the command must fail with "did NOT land"
  and `Verified: false`.

The real binary was also exercised by hand (no hardware involved):

- `flash-esp32 --list-ports` on this host → only the FTDI USB-serial nodes, each
  labelled `USB 0403:6001 — known USB-serial bridge`; `ttyACM0` (the host's own
  root hub, `1d6b`) correctly excluded.
- `flash-esp32` with a stub `esptool` on PATH → happy path (identify ESP32-S3, write,
  verify) exits 0; a stub reporting `ESP8266EX` is refused with nothing written; a
  verify failure exits 1 with `VERIFICATION FAILED`.
- `setup-bitaxe` against a local AxeOS-shaped HTTP server → writes, reads back,
  confirms; the fallback pool survives; a second run is idempotent.
- esptool absent → the exact `pipx install esptool` remedy, exit 1, no crash; a
  `python3 -m esptool` that exists but cannot import the package is reported as
  "exists but does not run esptool", not as a found tool.

## What could NOT be verified (no hardware)

**No ESP32 and no Bitaxe were flashed or configured.** Nothing here is hardware
verification. Specifically unverified:

- real esptool behaviour on a real board: the 460800 default baud on a
  brown-out-prone board, the reset timing on Espressif's native USB-Serial-JTAG
  port, and whether `verify-flash` succeeds where the write-time MD5 already passed;
- that a real v2.15.0 Bitaxe accepts the `pools` object field-for-field — only the
  fields this wizard sets are asserted against the source; the rest are echoed back
  from the device's own report, which is the mitigation, but it is untested against
  firmware;
- sysfs depth on kernels other than this host's (the link is resolved before walking
  up, and two shapes are tried, but only one was seen);
- macOS behaviour beyond the name patterns (no VID is readable there, so all ports
  are offered as "name-matched only").

The unit tests assert this wizard's own logic against faithful fakes. They are not a
substitute for one flash of a known-good board.
