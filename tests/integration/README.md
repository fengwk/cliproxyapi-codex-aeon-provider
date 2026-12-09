# Aeon black-box smoke

Supply a trusted locally built CPA **v8.1.8** executable and the matching native
Aeon library for the current OS/architecture. From the module root:

```sh
CPA_BINARY=/absolute/path/to/cli-proxy-api \
AEON_PLUGIN=/absolute/path/to/cliproxyapi-codex-aeon-provider.so \
go test -count=1 -tags=integration ./tests/integration -v
```

The test launches CPA with a temporary HOME and plugin store, embedded catalogs
and a loopback Aeon endpoint. It installs one synthetic auth only after checking
the model list, and returns fixture tool output (no tool is executed).
Missing artifacts are a failure, not a skip.
