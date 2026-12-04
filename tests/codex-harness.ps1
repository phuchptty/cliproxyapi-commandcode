param(
    [string]$Codex = 'codex',
    [string]$BaseUrl = 'http://127.0.0.1:8317/v1',
    [string]$Model = 'deepseek/deepseek-v4.1-flash'
)

$ErrorActionPreference = 'Stop'
$codexPath = (Get-Command $Codex -ErrorAction Stop).Source
$key = $env:CPA_CLIENT_KEY
if (!$key) {
    $config = Get-Content -LiteralPath (Join-Path $PSScriptRoot '../compose-config.yaml') -Raw
    $match = [regex]::Match($config, '(?m)^\s*api-keys\s*:\s*(?:#.*)?\r?\n\s*-\s*([^\r\n#]+)')
    if ($match.Success) { $key = $match.Groups[1].Value.Trim().Trim([char]34, [char]39) }
}
if (!$key) { throw 'Set CPA_CLIENT_KEY to run the Codex smoke test.' }

$parent = if ($env:ORCA_CHAT_SCRATCH_DIR) { $env:ORCA_CHAT_SCRATCH_DIR } else { [IO.Path]::GetTempPath() }
$fixture = Join-Path $parent ('cpa-codex-test-' + [guid]::NewGuid().ToString('N'))
$null = New-Item -ItemType Directory -Path $fixture
$oldKey = $env:CPA_HARNESS_CLIENT_KEY
try {
    git -C $fixture init --quiet
    if ($LASTEXITCODE) { throw 'Could not initialize the scratch repository.' }
    $brokenCode = 'function Add-Fixture([int]$A, [int]$B) { $A - $B }'
    $sourcePath = Join-Path $fixture 'add.ps1'
    $testPath = Join-Path $fixture 'test.ps1'
    $brokenCode | Set-Content -LiteralPath $sourcePath -Encoding ascii
    @'
. (Join-Path $PSScriptRoot 'add.ps1')
if ((Add-Fixture 2 3) -ne 5) { throw 'Incorrect addition' }
'FIXTURE_TEST_PASS'
'@ | Set-Content -LiteralPath $testPath -Encoding ascii
    $testHash = (Get-FileHash -LiteralPath $testPath).Hash

    $env:CPA_HARNESS_CLIENT_KEY = $key
    $argsForCodex = @(
        'exec', '--ephemeral', '--ignore-user-config', '--skip-git-repo-check', '--sandbox', 'workspace-write', '--json', '-m', $Model,
        '-c', 'model_provider=cpa_live',
        '-c', 'model_providers.cpa_live.name=CPA',
        '-c', "model_providers.cpa_live.base_url=$BaseUrl",
        '-c', 'model_providers.cpa_live.env_key=CPA_HARNESS_CLIENT_KEY',
        '-c', 'model_providers.cpa_live.wire_api=responses',
        '-c', 'model_providers.cpa_live.supports_websockets=false',
        '-c', 'model_providers.cpa_live.request_max_retries=0',
        '-c', 'model_providers.cpa_live.stream_max_retries=0',
        '-c', 'mcp_servers={}',
        '-c', 'windows.sandbox=unelevated',
        'Use only the provided exec_command client tool in this disposable workspace. Each exec_command call must set shell to powershell.exe and login to false. In three separate calls: read ./add.ps1, change its arithmetic from subtraction to addition, run ./test.ps1. Edit only add.ps1. Report the exact marker after the test runs.'
    )
    Push-Location -LiteralPath $fixture
    try {
        $ErrorActionPreference = 'Continue'
        $events = @(& $codexPath @argsForCodex 2>&1 | ForEach-Object {
            $line = [string]$_
            if ($line.StartsWith('{')) { $line | ConvertFrom-Json }
        })
        $code = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = 'Stop'
        Pop-Location
    }

    $commands = @($events | Where-Object {
        $_.type -eq 'item.completed' -and $_.item.type -eq 'command_execution' -and $_.item.exit_code -eq 0
    })
    $answer = @($events | Where-Object {
        $_.type -eq 'item.completed' -and $_.item.type -eq 'agent_message'
    } | Select-Object -Last 1)
    $toolOutput = $commands | ForEach-Object { $_.item.aggregated_output }
    $toolPassed = ($toolOutput -join ' ') -match 'FIXTURE_TEST_PASS'
    $sourceChanged = (Get-Content -LiteralPath $sourcePath -Raw).Trim() -cne $brokenCode
    $testUnchanged = (Get-FileHash -LiteralPath $testPath).Hash -eq $testHash
    if ($code -ne 0 -or $commands.Count -lt 3 -or !$toolPassed -or !$sourceChanged -or !$testUnchanged -or
        $answer[0].item.text -notmatch 'FIXTURE_TEST_PASS') {
        $failure = @($events | Where-Object type -eq 'turn.failed' | ForEach-Object { $_.error.message })
        throw "Codex did not complete the read, edit, and test loop (exit $code, commands $($commands.Count), source changed $sourceChanged, test unchanged $testUnchanged, tool marker $toolPassed). $($failure -join ' ')"
    }
    Write-Output 'PASS Codex read the file, fixed it, ran the test, and reported FIXTURE_TEST_PASS.'
} finally {
    $env:CPA_HARNESS_CLIENT_KEY = $oldKey
    $resolved = (Resolve-Path -LiteralPath $fixture).Path
    if ((Split-Path -Parent $resolved) -eq (Resolve-Path -LiteralPath $parent).Path) {
        Remove-Item -LiteralPath $resolved -Recurse -Force
    }
}
