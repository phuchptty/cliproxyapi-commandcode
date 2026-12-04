param(
    [string]$BaseUrl = 'http://127.0.0.1:8317',
    [string]$Model = 'deepseek/deepseek-v4.1-flash'
)

$ErrorActionPreference = 'Stop'
$key = $env:CPA_CLIENT_KEY
if (!$key) {
    $config = Get-Content -LiteralPath (Join-Path $PSScriptRoot '../compose-config.yaml') -Raw
    $match = [regex]::Match($config, '(?m)^\s*api-keys\s*:\s*(?:#.*)?\r?\n\s*-\s*([^\r\n#]+)')
    if ($match.Success) { $key = $match.Groups[1].Value.Trim().Trim([char]34, [char]39) }
}
if (!$key) { throw 'Set CPA_CLIENT_KEY to run completion tests.' }
$headers = @{ Authorization = "Bearer $key" }
$prompt = 'Reply with exactly: hello'

function Invoke-Completion([string]$Route, [hashtable]$Body) {
    $json = ConvertTo-Json -InputObject ($Body + @{ model = $Model }) -Depth 10 -Compress
    Invoke-WebRequest "$BaseUrl/v1/$Route" -Method Post -Headers $headers -ContentType 'application/json' -Body $json -UseBasicParsing -TimeoutSec 100
}

function Get-Events($Response) {
    if ([string]$Response.Headers['Content-Type'] -notmatch 'text/event-stream') {
        throw 'Expected a server-sent event stream.'
    }
    foreach ($line in ($Response.Content -split '\r?\n')) {
        if ($line.StartsWith('data: ') -and $line -ne 'data: [DONE]') {
            $line.Substring(6) | ConvertFrom-Json
        }
    }
}

$legacy = Invoke-Completion 'completions' @{ prompt = $prompt; max_tokens = 32; stream = $true }
$events = @(Get-Events $legacy)
if (($events.choices.text -join '').Trim() -cne 'hello' -or $legacy.Content -notmatch 'data: \[DONE\]') {
    throw 'Legacy completion stream did not return hello and terminate.'
}
Write-Output 'PASS /v1/completions streaming'

$responses = Invoke-Completion 'responses' @{ input = $prompt; max_output_tokens = 32; stream = $false }
$body = $responses.Content | ConvertFrom-Json
if ($body.object -ne 'response' -or ($body.output.content.text -join '').Trim() -cne 'hello') {
    throw 'Responses API did not return hello.'
}
Write-Output 'PASS /v1/responses'

$responses = Invoke-Completion 'responses' @{ input = $prompt; max_output_tokens = 32; stream = $true }
$events = @(Get-Events $responses)
$delta = @($events | Where-Object type -eq 'response.output_text.delta')
$finished = @($events | Where-Object type -eq 'response.completed')
if (($delta.delta -join '').Trim() -cne 'hello' -or $finished.Count -ne 1 -or $finished[0].response.usage.output_tokens -le 0) {
    throw 'Responses API stream did not return hello, a single completion, and usage.'
}
Write-Output 'PASS /v1/responses streaming'

$toolPrompt = 'Call get_weather for Hanoi. When a result is available, report the temperature and observation ID exactly as provided.'
$first = Invoke-Completion 'responses' @{
    input = $toolPrompt
    stream = $false
    tools = @(@{
        type = 'function'
        name = 'get_weather'
        description = 'Returns current weather.'
        parameters = @{ type = 'object'; properties = @{ city = @{ type = 'string' } }; required = @('city') }
    })
    tool_choice = @{ type = 'function'; name = 'get_weather' }
}
$call = @(($first.Content | ConvertFrom-Json).output | Where-Object type -eq 'function_call')
if ($call.Count -ne 1 -or $call[0].name -cne 'get_weather' -or !$call[0].call_id -or
    ($call[0].arguments | ConvertFrom-Json).city -notmatch '^Hanoi$') {
    throw 'Responses API did not return the expected get_weather function call.'
}
$weather = 'wx-' + [Guid]::NewGuid().ToString('N').Substring(0,8)
$output = @{ temperature_c = 29; observation_id = $weather } | ConvertTo-Json -Compress
$second = Invoke-Completion 'responses' @{
    stream = $false
    input = @(
        @{ type = 'message'; role = 'user'; content = $toolPrompt }
        @{ type = 'function_call'; name = $call[0].name; arguments = $call[0].arguments; call_id = $call[0].call_id }
        @{ type = 'function_call_output'; call_id = $call[0].call_id; output = $output }
    )
}
$answer = (($second.Content | ConvertFrom-Json).output.content.text -join '')
if ($answer -notlike "*$weather*" -or $answer -notlike '*29*') {
    throw 'Responses API did not use the client-supplied tool result.'
}
Write-Output 'PASS /v1/responses returned a function call and used the matching client result'

$definition = @{
    name = 'get_weather'
    description = 'Returns current weather.'
    parameters = @{ type = 'object'; properties = @{ city = @{ type = 'string' } }; required = @('city') }
}
$chatMessages = @(@{ role = 'user'; content = $toolPrompt })
$chatTools = @(@{ type = 'function'; function = $definition })
$chatChoice = @{ type = 'function'; function = @{ name = 'get_weather' } }
$chat = Invoke-Completion 'chat/completions' @{
    messages = $chatMessages; tools = $chatTools; tool_choice = $chatChoice; stream = $false
}
$chatChoiceResult = ($chat.Content | ConvertFrom-Json).choices[0]
$chatCall = @($chatChoiceResult.message.tool_calls)
if ($chatChoiceResult.finish_reason -ne 'tool_calls' -or $chatCall.Count -ne 1 -or
    $chatCall[0].function.name -ne 'get_weather' -or !$chatCall[0].id) {
    throw 'Chat Completions did not return the expected function call.'
}
$chatWeather = 'wx-' + [Guid]::NewGuid().ToString('N').Substring(0,8)
$chatOutput = @{ temperature_c = 29; observation_id = $chatWeather } | ConvertTo-Json -Compress
$chatNext = Invoke-Completion 'chat/completions' @{
    stream = $false
    messages = $chatMessages + @(
        $chatChoiceResult.message
        @{ role = 'tool'; tool_call_id = $chatCall[0].id; content = $chatOutput }
    )
}
$answer = ($chatNext.Content | ConvertFrom-Json).choices[0].message.content
if ($answer -notlike "*$chatWeather*" -or $answer -notlike '*29*') {
    throw 'Chat Completions did not use the matching client tool result.'
}
Write-Output 'PASS /v1/chat/completions function call and client result'

$chatStream = Invoke-Completion 'chat/completions' @{
    messages = $chatMessages; tools = $chatTools; tool_choice = $chatChoice; stream = $true
}
$chatEvents = @(Get-Events $chatStream)
$chatDeltas = @($chatEvents | ForEach-Object {
    foreach ($choice in $_.choices) { $choice.delta.tool_calls }
} | Where-Object { $_ })
if ($chatDeltas.Count -eq 0 -or (($chatDeltas.function.name -join '') -ne 'get_weather') -or
    !$chatDeltas[0].id -or $chatEvents.choices.finish_reason -notcontains 'tool_calls' -or
    $chatStream.Content -notmatch 'data: \[DONE\]') {
    throw 'Chat Completions did not stream the expected tool call and finish.'
}
Write-Output 'PASS /v1/chat/completions streaming function call'


$readTool = @{ type = 'function'; function = @{
    name = 'read_file'
    description = 'Read a text file from the API client workspace.'
    parameters = @{ type = 'object'; properties = @{ path = @{ type = 'string' } }; required = @('path') }
} }
$listTool = @{ type = 'function'; function = @{
    name = 'list_files'
    description = 'List files in the API client workspace.'
    parameters = @{ type = 'object'; properties = @{} }
} }
$clientTools = Invoke-Completion 'chat/completions' @{
    messages = @(
        @{ role = 'system'; content = 'Use the user-supplied read_file function when asked to inspect a file.' }
        @{ role = 'user'; content = 'Call read_file to read fixture.txt. Wait for the result before answering.' }
    )
    tools = @($readTool, $listTool)
    tool_choice = 'auto'
    stream = $true
}
$clientToolCalls = @(Get-Events $clientTools | ForEach-Object {
    foreach ($choice in $_.choices) { $choice.delta.tool_calls }
} | Where-Object { $_ })
if ($clientToolCalls.Count -eq 0 -or $clientToolCalls[0].function.name -ne 'read_file' -or
    ($clientToolCalls[0].function.arguments | ConvertFrom-Json).path -ne 'fixture.txt') {
    throw 'Chat Completions did not select the client read_file function under automatic tool choice.'
}
Write-Output 'PASS /v1/chat/completions automatic tool choice with read_file collision'


$parallelHistory = @(
    @{ role = 'system'; content = 'Use the client functions read_file and list_files. When results are present, summarize them without calling either function again.' }
    @{ role = 'user'; content = 'Read fixture.txt and list the workspace. Report the file content and the other file name.' }
    @{ role = 'assistant'; content = $null; tool_calls = @(
        @{ id = 'call_read_fixture'; type = 'function'; function = @{ name = 'read_file'; arguments = '{"path":"fixture.txt"}' } }
        @{ id = 'call_list_fixture'; type = 'function'; function = @{ name = 'list_files'; arguments = '{}' } }
    ) }
    @{ role = 'tool'; tool_call_id = 'call_read_fixture'; content = 'The file contains the exact text QUARTZ_743.' }
    @{ role = 'tool'; tool_call_id = 'call_list_fixture'; content = 'fixture.txt and notes_962.txt' }
)
$parallelReply = Invoke-Completion 'chat/completions' @{
    messages = $parallelHistory; tools = @($readTool, $listTool); tool_choice = 'auto'; stream = $true
}
$parallelEvents = @(Get-Events $parallelReply)
$parallelText = $parallelEvents.choices.delta.content -join ''
if ($parallelText -notmatch 'QUARTZ_743' -or $parallelText -notmatch 'notes_962\.txt' -or
    $parallelEvents.choices.finish_reason -notcontains 'stop') {
    throw 'Chat Completions did not answer from both matched client tool results.'
}
Write-Output 'PASS /v1/chat/completions streaming follow-up with two client tool results'
