#!/usr/bin/env bash
# Keep the platform contract commands identical in primary and standalone CI.
set -euo pipefail

case "$1" in
    unix-http)
        go test -count=1 ./internal/handler -run 'TestProxyUnixHTTP(PreservesHostAndForwardsBody|MultipleSocketsAreIsolated|MaxConnectionsAreIsolatedPerBackend|KeepAliveAndGenerationRetirement|ServerSentEventsStreaming|WebSocketPassthrough)$'
        ;;
    semantic-noop)
        go test -count=1 ./internal/server -run 'Test(SemanticNoop|CanonicalEquivalent|ChangedFileSecret|ManagedNoop|NoopAssessment|OpaqueReloadInputs|ServingChangeAssessment)'
        ;;
    *)
        echo "Unknown platform contract: $1" >&2
        exit 1
        ;;
esac
