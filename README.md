# CommandCode login for CLIProxyAPI

This native credential-provider plugin connects CPA v8 to CommandCode Studio's CLI login. CPA stores the issued API key and account details in its configured auth directory. The plugin implements login, credential parsing and the refresh hook. CommandCode issues a key in this flow, so a revoked key requires a new sign-in. Model discovery and inference require a separate executor.

## Test with Docker Compose

From this directory run:

```powershell
docker buildx build --output type=local,dest=plugins/linux .
docker compose up -d
.\tests\compose-login.ps1 -Fixture
```

Compose reads the management key from the local `.env` file. On a fresh checkout, create it once with `"CPA_MANAGEMENT_KEY=$([guid]::NewGuid().ToString('N'))" | Set-Content .env`, or set `CPA_MANAGEMENT_KEY` in your shell.

The build exports `plugins/linux/commandcode.so` for the Docker engine's Linux architecture. Compose mounts that file read-only into the official CPA v8.1.4 image.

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

- `GET /v8/management/plugins/commandcode/quota?auth_index=<index>` returns the plan, remaining credits, usage cost and request count, and available rolling and organization limits.
- `GET /v0/management/plugins/commandcode/account?auth_index=<index>` also returns account identity, organization, and billing dates. If identity succeeds but a billing or usage request fails, this response includes the available sections and an `errors` object.

The plugin uses the selected credential for four read-only requests to CommandCode. The account responses omit the API key.

## Releases

Each push to `main` runs the release workflow. It increments the patch version from the highest stable Git tag (starting with `v0.1.1`), embeds that version in each library, and publishes a GitHub release with the changelog and platform archives.

Release targets are Linux AMD64 and ARM64, Windows AMD64, and macOS Intel and Apple Silicon. Extract the matching archive and install its `commandcode.so`, `commandcode.dll`, or `commandcode.dylib` in the CPA plugin directory.
