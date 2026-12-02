# Upload pacing: large uploads

[`large-upload.toml`](large-upload.toml) paces POST, PUT and PATCH bodies on
`/upload/` with one process-wide 8 MB/s budget. Other routes, downloads and
GET requests are not paced. The budget is sized at 80% of an 80 Mbit/s
downlink; measure your own link and adjust it.

```sh
jul check -config examples/upload-pacing/large-upload.toml
```

Sizing choices:

- `max_upload_duration = "3h"` lets a 20 GB body finish even when about four
  uploads share the budget (20 GB ÷ 2 MB/s ≈ 2.8 h).
- The listener `read_timeout` (`3h30m`) is above `max_upload_duration`, so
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
