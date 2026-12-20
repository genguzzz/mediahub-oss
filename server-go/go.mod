module github.com/genguzzz/mediahub-oss/server-go

go 1.26.0

require (
	github.com/coder/websocket v1.8.16
	github.com/dlclark/regexp2 v1.12.0
	github.com/genguzzz/agentd/clients/go v0.1.0
	golang.org/x/net v0.65.0
	golang.org/x/text v0.45.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sys v0.51.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

// agentd v0.1.0's client decodes every line's "status" as an int and fails on the SDK's string ones
// (system/status, task_notification); third_party/agentd is v0.1.0 with that fixed. Drop once agentd tags the fix.
replace github.com/genguzzz/agentd/clients/go => ./third_party/agentd
