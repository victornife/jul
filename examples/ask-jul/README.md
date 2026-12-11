# Ask Jul: runnable no-secret example

This example runs `jul ask` through its real settings parser without a
provider, credential or network access. Use it to check that your build
includes Ask Jul and that your settings file is accepted before you connect a
provider. The full walkthrough is in the [Ask Jul guide](../../docs/ask-jul.md).

| File | Purpose |
| --- | --- |
| [`provider.example.toml`](provider.example.toml) | Provider settings with a reserved, unreachable example host and a credential *reference* |
| [`disabled.toml`](disabled.toml) | Settings that keep provider help off |
| [`run.sh`](run.sh) | Runs four questions and cleans up after itself |

## Run it

```bash
go build -tags askjul -o jul ./cmd/jul
examples/ask-jul/run.sh ./jul
```

The script copies the settings into a temporary directory with mode `0600`,
unsets `JUL_ASK_JUL_CREDENTIAL`, and runs without a terminal, so Ask Jul never
sends a request. Expected results:

| Step | Command | Expected |
| --- | --- | --- |
| 1 | `jul ask "How do I start and validate a first reverse proxy?"` | `disabled (feature_disabled)`, excerpts and sources for `docs/getting-started.md#proxy-to-a-backend` and `docs/cli.md#jul-check` |
| 2 | `jul ask "Does this build include the NGINX importer?"` | Without `-tags importer`: `unsupported (required_capability_not_compiled)` and `This build does not include: importer.` |
| 3 | `jul ask --settings provider.toml "How do I validate a configuration with jul check?"` | `No provider request was sent: confirmation requires an interactive terminal.` and `Provider egress: not_sent` |
| 4 | `jul ask --settings disabled.toml "…"` | `disabled (feature_disabled)` with the same local sources |

Every step exits `0`. The script deletes its temporary directory on exit,
so there is nothing to reset or clean up. CI runs the same settings files
through `jul ask` in `TestAskJulExampleSettingsRunWithoutSecrets`
(`cmd/jul/askjul_example_test.go`).

On Windows, run the same commands from PowerShell with `.\jul.exe` and copies
of the settings files in your user profile.

## Use it with a real provider

Only with a provider and model your organisation has approved:

1. Copy `provider.example.toml` to a private location such as
   `~/.config/jul/ask-jul.toml` and run `chmod 600` on it.
2. Replace `endpoint`, `allowed_host` and `model` with the approved values.
3. Make `JUL_ASK_JUL_CREDENTIAL` available through your secret manager.
4. Run `jul ask --settings ~/.config/jul/ask-jul.toml` in a terminal, review
   each request, and answer `y` only when it shows what you expect.

If you see `settings_invalid`, check the file mode and compare the file with
the settings rules in the guide.
