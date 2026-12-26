# Upload pacing: large uploads

For independent named upload pools with optional idle-reservation lending,
validate [`named-pools.toml`](named-pools.toml) from the repository root:

```sh
go run ./cmd/jul check -config examples/upload-pacing/named-pools.toml
```

It uses the same 100 MB/s parent, 60 MB/s Media reservation and 40 MB/s
Exports reservation as the [download example](../download-pacing/README.md).
Start the same three local origins and use the same lab effective-version key
setup. Run
`jul serve -config examples/upload-pacing/named-pools.toml` instead. Use a
nonempty local file (at most 16 MiB) and verify that the origins report its
SHA-256 digest:

```sh
sha256sum ./upload.bin
curl -fsS -T ./upload.bin http://127.0.0.1:18080/exports/body &
curl -fsS -T ./upload.bin http://127.0.0.1:18080/media/body &
curl -fsS -T ./upload.bin http://127.0.0.1:18080/direct/body &
curl -fsS -o /dev/null -w 'interactive: %{http_code}\n' http://127.0.0.1:18080/interactive
wait
```

The direct route uses the upload parent only, and `/interactive` remains
unpaced. To compare against hard caps, turn off `lend_unused_capacity` while
keeping the saved reservations and bindings. To compare against flat
pacing, additionally remove both `upload_pacing_subpool` bindings and child
tables, leaving the upload method opt-ins in place.

[`large-upload.toml`](large-upload.toml) paces POST, PUT and PATCH bodies on
`/upload/` and `/api/` with one process-wide 8 MB/s budget. Other routes, downloads and
GET requests are not paced. The budget is sized at 80% of an 80 Mbit/s
downlink; measure your own link and adjust it.

```sh
jul check -config examples/upload-pacing/large-upload.toml
```

Sizing choices:

- `/upload/` overrides `upload_max_duration = "3h"`, which lets a 20 GB body
  finish even when about four uploads share the budget (20 GB ÷ 2 MB/s ≈
  2.8 h), and `upload_admission_timeout = "2s"` for background sync clients.
  `/api/` keeps the global `250ms` admission wait and `1h` limit. Both routes
  share one budget.
- `client_max_body_size` does not extend the duration limit: a 25 GB body
  also needs `rate × upload_max_duration` to cover it.
- The listener `read_timeout` (`3h30m`) is above every duration limit, so
  paced bodies end with an attributable `408 upload_max_duration` instead of
  a transport cut.
- `proxy_send_timeout = "5m"` tolerates budget waits between writes to the
  upstream.
- `max_active_requests = 32` and `max_pending_requests = 0` bound concurrent
  uploads at the upstream independently of the byte budget. Saturation
  remains `503`; budget admission refusals are `429` with `Retry-After`.

Observe `jul_upload_pacing_waiters`, `jul_upload_pacing_refusals_total` and
`jul_upload_pacing_failures_total`, and the access-log `pacing_reason`. See the
[upload pacing reference](../../docs/upload-pacing.md).
