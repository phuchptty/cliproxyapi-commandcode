param([switch]$Fixture)

$ErrorActionPreference = "Stop"
$key = $env:CPA_MANAGEMENT_KEY
if (!$key) {
    $line = Get-Content -LiteralPath (Join-Path $PSScriptRoot "../.env") |
        Where-Object { $_ -match "^CPA_MANAGEMENT_KEY=" } | Select-Object -First 1
    if ($line) { $key = $line.Substring("CPA_MANAGEMENT_KEY=".Length).Trim() }
}
if (!$key) { throw "Set CPA_MANAGEMENT_KEY before running the login test." }
$headers = @{Authorization = "Bearer $key"}
$base = "http://127.0.0.1:8317/v8/management"
$login = Invoke-RestMethod "$base/oauth/auth-url?provider=commandcode" -Headers $headers
$setupURL = [uri]$login.url
if ($Fixture) {
    $null = Invoke-WebRequest $setupURL.GetLeftPart([UriPartial]::Path) -UseBasicParsing
    $script = (Invoke-WebRequest ($setupURL.GetLeftPart([UriPartial]::Path) + '/helper.ps1') -UseBasicParsing).Content
    if ($script -is [byte[]]) { $script = [Text.Encoding]::UTF8.GetString($script) }
    $script = $script.Replace('__CMDC_TICKET__', $setupURL.Fragment.Substring(1))
    $job = Start-Job -ScriptBlock {
        param($source)
        function Start-Process($url) { Write-Host "Fixture browser URL: $url" }
        & ([scriptblock]::Create($source))
    } -ArgumentList $script
    try {
        $userId = "compose-test-" + [guid]::NewGuid().ToString("N")
        $fields = @{state=$login.state; userId=$userId; userName="Compose test"; apiKey="synthetic-key"; keyName="fixture"}
        $localCallback = $null
        for ($i=0; $i -lt 40 -and $job.State -in 'NotStarted','Running'; $i++) {
            $messages = ($job.ChildJobs[0].Information | ForEach-Object { $_.ToString() }) -join "`n"
            if ($messages -match 'Listening on (http://127\.0\.0\.1:[1-9][0-9]*/callback)\.' -and
                $messages.Contains('Fixture browser URL: ')) {
                $localCallback = $Matches[1]
                break
            }
            Start-Sleep -Milliseconds 250
        }
        if (!$localCallback) { throw 'The helper did not announce its assigned callback port.' }
        $browserCallback = [uri]::EscapeDataString($localCallback)
        if (!$messages.Contains("https://commandcode.ai/studio/auth/cli?callback=$browserCallback&mode=redirect&state=$($login.state)")) {
            throw 'The Studio sign-in URL did not use the assigned callback port.'
        }
        $ready = Invoke-WebRequest $localCallback -UseBasicParsing -TimeoutSec 5
        if ($ready.Content -notmatch 'waiting for CommandCode') { throw 'The callback listener did not report ready.' }
        try {
            $null = Invoke-WebRequest $localCallback -Method Post -Headers @{Origin='https://unrelated.example'} -Body $fields -UseBasicParsing -TimeoutSec 5
            throw 'The helper accepted a callback from an unrelated origin.'
        } catch [Net.WebException] {
            if ([int]$_.Exception.Response.StatusCode -ne 403) { throw }
        }
        $landing = Invoke-WebRequest $localCallback -Method Post -Headers @{Origin='null'} -Body $fields -UseBasicParsing -TimeoutSec 30
        if ($landing.Content -notmatch '<textarea id="callback"[^>]*>([^<]+)</textarea>') {
            throw 'The browser completion page did not display the encrypted URL.'
        }
        $browserUrl = [Net.WebUtility]::HtmlDecode($Matches[1])
        $null = Wait-Job $job -Timeout 10
        $callbackUrl = Receive-Job $job
        if ($job.State -ne 'Completed') { throw 'The Windows helper did not finish.' }
        if ($browserUrl -cne [string]$callbackUrl) { throw 'Browser and PowerShell callback URLs differ.' }
        if ([Net.NetworkInformation.IPGlobalProperties]::GetIPGlobalProperties().GetActiveTcpListeners() |
            Where-Object { $_.Port -eq ([uri]$localCallback).Port }) { throw 'The helper left the callback listener open.' }
        $uri = [uri]$callbackUrl
        if ($uri.GetLeftPart([UriPartial]::Path) -ne $localCallback -or
            $uri.Query -notmatch '^\?state=[a-f0-9]+&code=([A-Za-z0-9_-]+)$') {
            throw 'The Windows helper did not return an encrypted callback URL.'
        }
        $encoded = $Matches[1].Replace('-','+').Replace('_','/')
        $bytes = [Convert]::FromBase64String($encoded.PadRight(($encoded.Length + 3) -band (-bnot 3), '='))
        if ([Text.Encoding]::UTF8.GetString($bytes).Contains('synthetic-key')) {
            throw 'The encrypted envelope contained a plaintext credential.'
        }
        $pending = Invoke-RestMethod "$base/oauth/status?state=$($login.state)" -Headers $headers
        if ($pending.status -ne 'wait') { throw 'Login completed before the URL was submitted.' }
        $body = @{provider='commandcode'; redirect_url=$uri.AbsoluteUri} | ConvertTo-Json
        $null = Invoke-RestMethod "$base/oauth/callback" -Method Post -ContentType 'application/json' -Body $body -Headers $headers
    } catch { Receive-Job $job -ErrorAction Continue | Out-Null; throw } finally { Remove-Job $job -Force }
} else {
    Start-Process $login.url
}
$deadline = (Get-Date).AddMinutes(5)
do {
    Start-Sleep -Seconds 1
    $result = Invoke-RestMethod "$base/oauth/status?state=$($login.state)" -Headers $headers
} while ($result.status -eq "wait" -and (Get-Date) -lt $deadline)
if ($result.status -ne "ok") { throw "Login ended with status $($result.status). $($result.error)" }
if ($Fixture) {
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        $hash = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes("$userId" + [char]0 + "fixture"))
    } finally { $sha.Dispose() }
    $name = "commandcode-" + [BitConverter]::ToString($hash, 0, 16).Replace("-", "").ToLowerInvariant() + ".json"
    $stored = Invoke-RestMethod "$base/credentials/download?name=$name" -Headers $headers
    if ($stored.userId -ne $userId -or $stored.apiKey -ne "synthetic-key") { throw "Stored fixture did not match." }
    $null = Invoke-RestMethod "$base/credentials?name=$name" -Headers $headers -Method Delete
    Write-Output "Compose login passed. CPA saved the fixture and the test removed it."
} else {
    Write-Output "CommandCode login succeeded. CPA saved your credential."
}
