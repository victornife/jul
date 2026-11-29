# upstream-next-upstream-runtime

Repository-authored, sanitized NGINX migration fixture for issue #406. It uses only synthetic local addresses, hostnames, paths, and values; it contains no production configuration, credentials, private keys, external endpoints, or user traffic.

The exact assessment contract, candidate disposition, categories, origin, and license are recorded in `manifest.json`. It exercises the bounded `proxy_next_upstream` -> `[servers.locations.resilience].retry_on` translation as `approximated` (`NGX_LOCATION_PROXY_NEXT_UPSTREAM`), documenting that Jul decouples passive circuit-breaker accounting (`circuit_on`) from `retry_on` and honors upstream `Retry-After` as a bounded backoff floor. The real-Jul HTTP 503 failover E2E lives in `cmd/jul/corpus_runtime_test.go` (`TestNGINXCorpusProxyNextUpstreamStatusFailoverRealE2E`).
