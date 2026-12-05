# Update the demo workbench without changing other publishers or opaque consumer aliases.
Import-Module (Join-Path $PSScriptRoot 'McpClient.psm1')
function Update-LoomShellWorkbench {
    param(
        [Parameter(Mandatory)]$Client,
        [Parameter(Mandatory)][string]$BaseUrl,
        [string]$AdminToken,
        [string[]]$OwnedChannels = @(),
        [hashtable]$Access
    )
    $url = "$BaseUrl/api/v1/services/workbench"
    $read = Invoke-LoomHttp -Client $Client -Url $url -Token $AdminToken
    if ($read.Status -ne 200) { throw "Read workbench failed: $($read.Raw)" }
    $svc = $read.Body
    $legacy = @{'linux-151'='bash'; 'windows-local'='powershell'}
    $changed = $false
    foreach ($member in $svc.actions) {
        $source = $member.source
        if ($OwnedChannels -ccontains $source.channel -and $legacy[$source.channel] -ceq $source.app -and $source.action -cin 'exec_command','write_stdin') {
            $source.app = 'shell'
            $changed = $true
        }
    }
    $policy = $svc.access
    if ($PSBoundParameters.ContainsKey('Access')) {
        $changed = $changed -or ([bool]$policy.require_https -ne [bool]$Access.require_https) -or ([string]$policy.credential_env -cne [string]$Access.credential_env)
        $policy = $Access
    }
    if (!$changed) { return $svc }
    $updated = Invoke-LoomHttp -Client $Client -Url $url -Token $AdminToken -Method PUT -Body @{actions=$svc.actions;access=$policy;publish=$svc.publish}
    if ($updated.Status -ne 200) { throw "Update workbench failed: $($updated.Raw)" }
    return $updated.Body
}
Export-ModuleMember -Function Update-LoomShellWorkbench
