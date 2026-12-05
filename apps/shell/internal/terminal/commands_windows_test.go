package terminal

const (
	testMixedOutput       = "Write-Output 'hello 世界'; [Console]::Error.WriteLine('stderr'); exit 7"
	testPrintHome         = "Write-Output $env:USERPROFILE"
	testDelayedOutput     = "Start-Sleep -Milliseconds 1000; Write-Output 'tail'"
	testPipeEOF           = "$x=[Console]::In.ReadToEnd(); Write-Output ('eof:'+ $x.Length)"
	testPrompt            = "$name = Read-Host 'name'; Write-Output ('hello ' + $name)"
	testReply             = "loom\r"
	testLargeOutput       = "[Console]::Write(('a' * 5000)); Start-Sleep -Seconds 1; Write-Output 'END'"
	testSleepThenDone     = "Start-Sleep -Seconds 3; Write-Output 'done'"
	testSleepLong         = "Start-Sleep -Seconds 30"
	testWriteUntilStopped = "while ($true) { [Console]::Write('x'); Start-Sleep -Milliseconds 50 }"
)
