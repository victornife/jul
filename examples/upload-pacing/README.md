# Upload pacing: large uploads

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
