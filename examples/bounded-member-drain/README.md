# Bounded member maintenance

This local example uses a file-owned, two-member HTTP pool and a loopback-only
administrative listener. It demonstrates the distinction between maintenance
intent, bounded observation, and a separately authorized force operation.

1. Provide distinct, high-entropy secret values of at least 32 characters for `JUL_ADMIN_TOKEN`,
   `JUL_DRAIN_OBSERVE_TOKEN` and `JUL_DRAIN_FORCE_TOKEN` in your environment.
   Validate the example with
   `jul check -config examples/bounded-member-drain/jul.toml -skip-static-roots`.
2. Run two local HTTP test origins on ports 8081 and 8082. To exercise
   in-flight work, initially set the first member's `maintenance` to `false`,
   start Jul with this configuration, and open a long-running request routed
   to that origin. Change it back to `true` and reload the file. New requests
   now target the second origin.
3. In the Console Apps member detail, or through the versioned local API,
   read the first member's current generation and start an observation.
   The observer can observe and cancel, but cannot force. If observation
   expires with active requests, it reports incomplete without terminating
   those requests.
4. Only if the workload owner has authorized interruption, use the separate
   force-operator principal, re-read the generation, and explicitly confirm
   force. Escalating an incomplete observation requires its operation token.
   Check the resulting `safe_to_stop` evidence; an expired timer alone is
   not sufficient.
5. To resume, remove maintenance in the file and reload. A previous deadline
   is never restored on restart. Repeat the check separately on each Jul
   process if using a fleet.

See the [operator guide](../../docs/upstreams.md#bounded-observation-and-explicit-forced-termination)
for exact request bodies, status fields, time bounds, and unsupported protocols.
Do not place production tokens in this example or in shell history.
