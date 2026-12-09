# Aeon black-box smoke

Supply a trusted locally built CPA **v8.1.19** executable and the matching native
Aeon library for the current OS/architecture. From the module root:

```sh
CPA_BINARY=/absolute/path/to/cli-proxy-api \
AEON_PLUGIN=/absolute/path/to/cliproxyapi-codex-aeon-provider.so \
go test -count=1 -tags=integration ./tests/integration -v
```

The test launches CPA with a temporary HOME and plugin store, embedded catalogs
and a loopback Aeon endpoint. It starts with a synthetic native Codex account, obtains its actual index via CPA management, and installs a token-free Aeon binding after checking the model list. Tool output is a fixture; no tool is executed.
It also restarts CPA against the same directories and mock cloud, checks that the binding still works and the old response ID does not, and asserts the exact outgoing text for a warm turn versus cold transcript replay. Missing artifacts are a failure, not a skip.

The binding console test starts a separate clean CPA with a synthetic account. It verifies the registered menu, management authentication, a token-free, idempotent binding, an unchanged Codex source file, and read-only model discovery. To also click the login, bind, model check and enable/disable controls in a mobile-sized browser, install Python Playwright and Chromium and set `AEON_CONSOLE_BROWSER=1` for the same command. The browser fixture only allows requests to the test host.
