# CommandCode login for CLIProxyAPI

This native plugin connects CPA v8 to CommandCode Studio's CLI login and runs text completions through the official CommandCode CLI. CPA stores the issued API key and account details in its configured auth directory. A revoked CommandCode key requires a new sign-in.

## Test with Docker Compose

From this directory run:

```powershell
docker buildx build --output type=local,dest=plugins/linux .
docker compose up -d --build
.\tests\compose-login.ps1 -Fixture
```

Compose reads the management key from the local `.env` file. On a fresh checkout, create it once with `"CPA_MANAGEMENT_KEY=$([guid]::NewGuid().ToString('N'))" | Set-Content .env`, or set `CPA_MANAGEMENT_KEY` in your shell.

The build exports `plugins/linux/commandcode.so` for the Docker engine's Linux architecture. Compose mounts it read-only into a CPA v8.1.4 image with Node.js 24 and CommandCode CLI 1.93.3 installed.

Pass `--build-arg PLUGIN_VERSION=0.2.0` to the build to set the plugin version reported by CPA. It defaults to `0.1.0`. After rebuilding the file, run `docker compose up -d --force-recreate cpa` to reload it.

The fixture test simulates Studio sign-in, submits the encrypted URL to CPA as the dialog would, checks the saved credential, and removes the test record. To sign in with your own CommandCode account, run `.\tests\compose-login.ps1` and review the script on the setup page. Click **Copy PowerShell command**, paste the one-line command into a PowerShell tab in Windows Terminal with Ctrl+Shift+V, and press Enter. The command fetches the script from CPA and verifies its SHA-256 digest before running it. Keep the command private since it includes the short-lived login ticket. CPA listens on host loopback port 8317. The Windows helper receives the Studio callback on a free loopback port selected by Windows on the browser machine. For remote hosting, set `CMDC_PUBLIC_URL=https://your-cpa-host` to the HTTPS base URL that serves CPA management and plugin resource routes. Then use **Open link** in the stock OAuth dialog to open the setup page. After Studio sign-in, copy the encrypted URL from the browser confirmation page or PowerShell. Paste it into **Callback URL** in step 2 of the same CPA OAuth dialog and click the submit button. The helper only listens on the local browser machine. Each script is tied to one login session and expires after five minutes.

Use `docker compose logs cpa` to inspect startup or `docker compose down` to stop. The named auth volume retains your credentials between runs.

## Install

Copy `plugins/windows/amd64/commandcode.dll` into the same relative location under your CPA plugin directory's parent. To build for a different platform, use Go 1.23 or newer and a C compiler targeting the same architecture as CPA. For example, on Linux amd64:

```sh
CGO_ENABLED=1 go build -buildmode=c-shared -o plugins/linux/amd64/commandcode.so ./cmd/commandcode
```

To rebuild on Windows amd64 with MinGW on PATH:

```powershell
$env:CGO_ENABLED = '1'
go build -buildmode=c-shared -o plugins/windows/amd64/commandcode.dll ./cmd/commandcode
```

Merge this into CPA's config and restart the plugin-capable host:

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    commandcode:
      enabled: true
```

## Sign in

Run the following in PowerShell with your CPA management key in `CPA_MANAGEMENT_KEY`. Open the returned URL in a browser that shares CPA's loopback network. Studio sends a POST to `http://127.0.0.1:1445/callback`, so forward port 1445 when CPA runs remotely. After sign-in, copy the final URL from the browser address bar and paste it into the CommandCode OAuth dialog in CPA.

```powershell
$management = 'http://127.0.0.1:8317/v8/management/oauth'
$headers = @{ Authorization = "Bearer $env:CPA_MANAGEMENT_KEY" }
$login = Invoke-RestMethod "$management/auth-url?provider=commandcode" -Headers $headers
Start-Process $login.url
$redirect = Read-Host "Paste the final callback URL"
$payload = @{ provider = "commandcode"; redirect_url = $redirect } | ConvertTo-Json
Invoke-RestMethod "$management/callback" -Headers $headers -Method Post -ContentType "application/json" -Body $payload
do {
    Start-Sleep -Seconds 2
    $result = Invoke-RestMethod "$management/status?state=$($login.state)" -Headers $headers
} while ($result.status -eq 'wait')
$result
```

A final `ok` means CPA saved the credential. Each sign-in expires after five minutes. CPA can also parse the credential shape written by `poc-login/login.mjs`.

## Verify

The C ABI entry point is in `cmd/commandcode`. The implementation, tests, and embedded Windows setup assets live in `internal/plugin`.

Run `python tests/smoke.py <path-to-CPA-executable>` from this project after building the plugin. The test starts CPA on loopback with a temporary auth directory and exercises a synthetic callback through the management API.

The C ABI bridge follows the [official Go credential-provider example](https://github.com/router-for-me/CLIProxyAPI/tree/main/examples/plugin/auth/go). Its upstream license is included in CPA-LICENSE.

## Account and usage

CommandCode appears as a quota provider in CPA. With a CPA management key, use a CommandCode credential's `auth_index` from `GET /v8/management/credentials` to query:

- `GET /v8/management/plugins/commandcode/quota?auth_index=<index>` returns the plan, credits used and remaining for the current billing cycle, usage cost and request count, and available rolling and organization limits. The monthly quota bucket shows the remaining fraction and the billing reset date when CommandCode provides matching period data.
- `GET /v0/management/plugins/commandcode/account?auth_index=<index>` also returns account identity, organization, and billing dates. If identity succeeds but a billing or usage request fails, this response includes the available sections and an `errors` object.

The plugin uses the selected credential for four read-only requests to CommandCode. The account responses omit the API key.

## Model catalog

The plugin reads the public CommandCode client catalog from `GET /provider/v1/models?view=client` for model metadata. The CLI enforces the selected account's plan and model access at request time.

Use a CPA management key to read `GET /v0/management/plugins/commandcode/models` or force an upstream refresh with `POST /v0/management/plugins/commandcode/models/refresh`. A failed refresh preserves the last successful catalog.

## Text completions

CPA starts one headless CLI session per completion. CommandCode applies the selected account's CLI allowance, including Go. Send plain-text prompts to `/v1/completions`, `/v1/chat/completions`, or `/v1/responses`, with optional streaming. The CLI treats `max_tokens` as a length hint.

Import this cURL request into Postman after signing in. Replace `YOUR_CPA_CLIENT_KEY` with a key from CPA's `api-keys` config. Use `GET /v1/models` with the same key to find the model ID.

```sh
curl --request POST 'http://127.0.0.1:8317/v1/completions' \
  --header 'Authorization: Bearer YOUR_CPA_CLIENT_KEY' \
  --header 'Content-Type: application/json' \
  --data '{"model":"deepseek/deepseek-v4.1-flash","prompt":"Reply with exactly: hello","stream":false}'
```

For the Responses API, POST `{"model":"deepseek/deepseek-v4.1-flash","input":"Reply with exactly: hello","stream":true}` to `/v1/responses`.

Run `.\tests\compose-completions.ps1` against local CPA with a signed-in account. It exercises legacy streaming, Responses, and Chat Completions function calls and results. Successful requests consume the account's CLI allowance. Use `CPA_CLIENT_KEY` to override the Compose client key.

For deployments outside Compose, install Node.js 24 on CPA's PATH and run `npm install --prefix <absolute-install-dir> --ignore-scripts command-code@1.93.3`. Set `CMDC_CLI_ROOT` to that directory in CPA's environment. The Linux default is `/opt/commandcode`.

### Client function calls

Both `/v1/responses` and `/v1/chat/completions` support client function tools with JSON responses or streaming. The client executes the function and sends the result with the returned call ID.

For Chat Completions, use `messages` and nest each function definition under `tools[].function`. The response contains `choices[0].message.tool_calls`, or streamed `delta.tool_calls`. In the next request, append the assistant message with its `tool_calls`, then append a message with `role: "tool"`, the matching `tool_call_id`, and the result in `content`. Set `tool_choice` to `"none"` or omit a previously forced choice to let the model answer from the result.

Responses requests accept function tools with auto, none, required, or a named function choice. For a small round-trip test, send a function definition and a matching named tool choice:

```json
{
  "model": "deepseek/deepseek-v4.1-flash",
  "input": "Call get_weather for Hanoi, then report the temperature.",
  "stream": false,
  "tools": [{
    "type": "function",
    "name": "get_weather",
    "parameters": {
      "type": "object",
      "properties": { "city": { "type": "string" } },
      "required": ["city"]
    }
  }],
  "tool_choice": { "type": "function", "name": "get_weather" }
}
```

Run the function on your client. Send a second POST to /v1/responses with the original user text, the returned function call, and its result. Copy the actual call ID, function name, and arguments from the first response:

```json
{
  "model": "deepseek/deepseek-v4.1-flash",
  "stream": false,
  "input": [
    {"type":"message","role":"user","content":"Call get_weather for Hanoi, then report the temperature."},
    {"type":"function_call","call_id":"COPY_CALL_ID","name":"get_weather","arguments":"{\"city\":\"Hanoi\"}"},
    {"type":"function_call_output","call_id":"COPY_CALL_ID","output":"{\"temperature_c\":29}"}
  ]
}
```

Each request starts an isolated CLI run. The adapter registers the requested functions and replays the messages and matching results. The API client executes calls in its own workspace. Named and required choices use CLI instructions, and CPA returns HTTP 422 if the model fails to produce a matching call. Send explicit history for continuation. Hosted tools, namespace tools, custom tools, and previous_response_id continuation are outside this integration.

### Codex CLI

Point Codex at CPA's Responses endpoint. Set CPA_CLIENT_KEY in the Codex launch environment to a CPA client key and merge this into the Codex configuration:

```toml
model = "deepseek/deepseek-v4.1-flash"
model_provider = "cpa_commandcode"

[model_providers.cpa_commandcode]
name = "CommandCode via CPA"
base_url = "http://127.0.0.1:8317/v1"
env_key = "CPA_CLIENT_KEY"
wire_api = "responses"
supports_websockets = false
```

This path targets Codex requests with text history and client function tools. CommandCode handles the inference; Codex still owns the workspace, tool execution, and approval policy.

On Windows, run `.\tests\codex-harness.ps1` with Codex CLI on PATH and a signed-in CPA account, or supply the executable with `-Codex`. The smoke test uses a disposable Git repository, runs Codex with a workspace-write sandbox, and verifies the edit and actual test output. The run uses the account's CLI allowance.

## Releases

Each push to `main` runs the release workflow. It increments the patch version from the highest stable Git tag (starting with `v0.1.1`), embeds that version in each library, and publishes a GitHub release with the changelog and platform archives.

Release targets are Linux AMD64 and ARM64, Windows AMD64, and macOS Intel and Apple Silicon. Extract the matching archive and install its `commandcode.so`, `commandcode.dll`, or `commandcode.dylib` in the CPA plugin directory.
