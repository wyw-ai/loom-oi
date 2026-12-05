package terminal

const (
	testMixedOutput       = "printf 'hello 世界\\n'; printf 'stderr\\n' >&2; exit 7"
	testPrintHome         = "printf '%s' \"$HOME\""
	testDelayedOutput     = "sleep 1; printf tail"
	testPipeEOF           = "if read -r x; then exit 9; else printf eof; fi"
	testPrompt            = "printf 'name: '; read -r name; printf 'hello %s\\n' \"$name\""
	testReply             = "loom\n"
	testLargeOutput       = "printf '%05000d' 0; sleep 1; printf END"
	testSleepThenDone     = "sleep 3; printf done"
	testSleepLong         = "sleep 30"
	testWriteUntilStopped = "while true; do printf x; sleep .05; done"
)
