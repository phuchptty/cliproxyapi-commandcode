param([switch]$NoBrowser)

$ErrorActionPreference = 'Stop'
$studio = 'https://commandcode.ai'
$utf8 = [Text.Encoding]::UTF8

function Send-Reply($stream, $status, $body, $extra = '', $type = 'text/plain; charset=utf-8') {
    $bytes = $utf8.GetBytes($body)
    $header = "HTTP/1.1 $status`r`nConnection: close`r`nCache-Control: no-store`r`nContent-Type: $type`r`nContent-Length: $($bytes.Length)`r`n$extra`r`n"
    $headerBytes = $utf8.GetBytes($header)
    $stream.Write($headerBytes, 0, $headerBytes.Length)
    $stream.Write($bytes, 0, $bytes.Length)
}

function New-CallbackUrl($setup, $fields, $callback) {
    $payload = @{}
    foreach ($name in 'apiKey','userId','userName','keyName') {
        $value = $fields[$name]
        if ($value -isnot [string] -or !$value.Trim()) { throw 'CommandCode returned an incomplete credential.' }
        $payload[$name] = $value
    }
    $key = [Convert]::FromBase64String($setup.key)
    $aes = [Security.Cryptography.Aes]::Create()
    $mac = New-Object Security.Cryptography.HMACSHA256
    try {
        $aes.Key = [byte[]]$key[0..31]
        $aes.GenerateIV()
        $mac.Key = [byte[]]$key[32..63]
        $plain = $utf8.GetBytes(($payload | ConvertTo-Json -Compress))
        $encryptor = $aes.CreateEncryptor()
        try { $encrypted = $encryptor.TransformFinalBlock($plain, 0, $plain.Length) }
        finally { $encryptor.Dispose() }
        $sealed = [byte[]]($aes.IV + $encrypted)
        $tag = $mac.ComputeHash([byte[]]($utf8.GetBytes($setup.state) + $sealed))
        # The URL carries the IV, ciphertext and authentication tag. The key and JSON stay local.
        $encryptedEnvelope = [Convert]::ToBase64String([byte[]]($sealed + $tag)).TrimEnd('=').Replace('+','-').Replace('/','_')
        return "${callback}?state=$($setup.state)&code=$encryptedEnvelope"
    } finally {
        $aes.Dispose()
        $mac.Dispose()
    }
}

$listener = $null
try {
    $ticket = '__CMDC_TICKET__'.Replace('-','+').Replace('_','/')
    $ticket = $ticket.PadRight(($ticket.Length + 3) -band (-bnot 3), '=')
    $setup = $utf8.GetString([Convert]::FromBase64String($ticket)) | ConvertFrom-Json
    if ($setup.state -cnotmatch '^[a-f0-9]{64}$') { throw 'Invalid CommandCode login state.' }
    $listener = New-Object Net.Sockets.TcpListener ([Net.IPAddress]::Loopback), 0
    $listener.ExclusiveAddressUse = $true
    try { $listener.Start() }
    catch { throw "Could not start the local CommandCode callback server. $($_.Exception.Message)" }
    $authority = "127.0.0.1:$($listener.LocalEndpoint.Port)"
    $callback = "http://$authority/callback"
    $login = "$studio/studio/auth/cli?callback=$([uri]::EscapeDataString($callback))&mode=redirect&state=$($setup.state)"
    Write-Host "Listening on $callback. Waiting for CommandCode sign-in..."
    if (!$NoBrowser) { Start-Process $login }
    $deadline = [DateTime]::UtcNow.AddMinutes(5)
    $done = $false
    $landed = $false
    while (!$landed -and [DateTime]::UtcNow -lt $deadline) {
        if (!$listener.Pending()) { Start-Sleep -Milliseconds 100; continue }
        $client = $listener.AcceptTcpClient()
        try {
            $stream = $client.GetStream()
            $stream.ReadTimeout = 3000
            $stream.WriteTimeout = 3000
            $streamDeadline = [DateTime]::UtcNow.AddSeconds(5)
            $header = New-Object Text.StringBuilder
            do {
                $byte = $stream.ReadByte()
                if ($byte -lt 0 -or $header.Length -ge 8192 -or [DateTime]::UtcNow -ge $streamDeadline) { throw [IO.IOException]::new('Invalid local HTTP request.') }
                $null = $header.Append([char]$byte)
            } until ($header.Length -ge 4 -and $header.ToString($header.Length-4,4) -eq "`r`n`r`n")
            $lines = $header.ToString() -split "`r`n"
            $verb,$path,$version = $lines[0].Split(' ')
            $headers = @{}
            foreach ($line in $lines | Select-Object -Skip 1) {
                $name,$value = $line.Split(':',2)
                if ($value) { $headers[$name] = $value.Trim() }
            }
            if ($headers.Host -ne $authority) {
                Send-Reply $stream '403 Forbidden' ''; continue
            }
            if ($verb -eq 'GET' -and ($path -eq '/callback' -or $path -ceq "/callback/complete?state=$($setup.state)")) {
                if ($done -and $path -ceq "/callback/complete?state=$($setup.state)") {
                    $escapedUrl = [Net.WebUtility]::HtmlEncode($callbackUrl)
                    $page = @"
<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>CommandCode sign-in complete</title>
<style>
body { font: 16px/1.5 system-ui, sans-serif; max-width: 42rem; margin: 3rem auto; padding: 0 1rem; }
textarea { width: 100%; box-sizing: border-box; }
</style>
<h1>CommandCode sign-in complete</h1>
<p>Copy this encrypted URL into the <strong>Callback URL</strong> field in step 2 of the same CPA dialog and submit it.</p>
<label for="callback">Encrypted callback URL</label>
<textarea id="callback" rows="5" readonly spellcheck="false">$escapedUrl</textarea>
<button id="copy">Copy callback URL</button>
<p id="status" role="status"></p>
<script>
document.getElementById('copy').onclick = async () => {
  const url = document.getElementById('callback');
  const status = document.getElementById('status');
  try {
    await navigator.clipboard.writeText(url.value);
    status.textContent = 'Copied. Paste the URL into CPA.';
  } catch {
    url.select();
    status.textContent = 'Press Ctrl+C to copy the selected URL.';
  }
};
</script>
</html>
"@
                    Send-Reply $stream '200 OK' $page "Referrer-Policy: no-referrer`r`n" 'text/html; charset=utf-8'
                    $landed = $true
                } elseif ($done) {
                    Send-Reply $stream '200 OK' 'Sign-in complete. Return to PowerShell for the encrypted callback URL.'
                } else {
                    Send-Reply $stream '200 OK' 'The local helper is running and waiting for CommandCode. Return to the CommandCode sign-in tab.'
                }
                continue
            }
            if ($path -ne '/callback') { Send-Reply $stream '404 Not Found' ''; continue }
            $cors = ''
            if ($headers.Origin -eq $studio) {
                $cors = "Access-Control-Allow-Origin: $studio`r`nAccess-Control-Allow-Methods: POST, OPTIONS`r`nAccess-Control-Allow-Headers: Content-Type`r`nAccess-Control-Allow-Private-Network: true`r`n"
            }
            if ($verb -eq 'OPTIONS') {
                if ($headers.Origin -eq $studio) { Send-Reply $stream '204 No Content' '' $cors }
                else { Send-Reply $stream '403 Forbidden' '' }
                continue
            }
            if ($done) { Send-Reply $stream '409 Conflict' 'Sign-in has already completed.' $cors; continue }
            $size = 0
            if ($verb -ne 'POST' -or ![int]::TryParse($headers['Content-Length'], [ref]$size) -or $size -lt 1 -or $size -gt 10000) {
                Send-Reply $stream '400 Bad Request' '' $cors; continue
            }
            $buffer = New-Object byte[] $size
            for ($offset = 0; $offset -lt $size; $offset += $read) {
                $read = $stream.Read($buffer,$offset,$size-$offset)
                if (!$read -or [DateTime]::UtcNow -ge $streamDeadline) { throw [IO.IOException]::new('Incomplete callback.') }
            }
            $contentType = ($headers['Content-Type'] -split ';')[0]
            # Browser form navigation can carry an opaque origin. The state below still must match.
            if ($headers.Origin -and $headers.Origin -ne $studio -and
                !($headers.Origin -ceq 'null' -and $contentType -eq 'application/x-www-form-urlencoded')) {
                Send-Reply $stream '403 Forbidden' 'Unexpected callback origin.'; continue
            }
            $body = $utf8.GetString($buffer)
            $fields = @{}
            switch ($contentType) {
                'application/x-www-form-urlencoded' {
                    foreach ($pair in ($body -split '&')) {
                        $name, $value = $pair.Split('=', 2)
                        if ($name) { $fields[[Net.WebUtility]::UrlDecode($name)] = [Net.WebUtility]::UrlDecode($value) }
                    }
                }
                'application/json' {
                    foreach ($property in ($body | ConvertFrom-Json).PSObject.Properties) { $fields[$property.Name] = $property.Value }
                }
                default { Send-Reply $stream '415 Unsupported Media Type' '' $cors; continue }
            }
            if ($fields.state -cne $setup.state) { Send-Reply $stream '403 Forbidden' '' $cors; continue }
            if ($fields.error) { Send-Reply $stream '400 Bad Request' 'CommandCode sign-in was declined.' $cors; break }
            try { $callbackUrl = New-CallbackUrl $setup $fields $callback }
            catch {
                Send-Reply $stream '400 Bad Request' 'Could not prepare the callback URL. Start a new login in CPA.' $cors
                throw 'Could not prepare the callback URL. Start a new login in CPA.'
            }
            $done = $true
            Write-Host 'Received the CommandCode callback.'
            $deadline = [DateTime]::UtcNow.AddSeconds(10)
            if ($headers['Content-Type'] -like 'application/json*') {
                Send-Reply $stream '200 OK' '{"success":true}' $cors 'application/json'
            } else {
                Send-Reply $stream '303 See Other' '' ($cors + "Location: /callback/complete?state=$($setup.state)`r`n")
            }
        } catch [IO.IOException] {
            continue
        } finally { $client.Dispose() }
    }
    if (!$done) { throw 'Sign-in did not complete. Start a new login in CPA and copy the new script.' }
    Write-Host 'Copy the entire encrypted URL below. Paste it into Callback URL in step 2 of the CPA dialog and click the button beside it.'
    Write-Output $callbackUrl
} finally {
    if ($listener) { $listener.Stop() }
}
