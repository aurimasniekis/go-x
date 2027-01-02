module github.com/aurimasniekis/go-x/examples/egressgateway

go 1.27.5

require (
	github.com/aurimasniekis/go-x/approval/core v0.1.0
	github.com/aurimasniekis/go-x/audit v0.3.1
	github.com/aurimasniekis/go-x/auditbuffer v0.1.0
	github.com/aurimasniekis/go-x/auditchain v0.11.0
	github.com/aurimasniekis/go-x/auth/token v0.11.0
	github.com/aurimasniekis/go-x/backoff v0.2.0
	github.com/aurimasniekis/go-x/credential/core v0.2.1
	github.com/aurimasniekis/go-x/gateway/core v0.3.2
	github.com/aurimasniekis/go-x/keyring v0.2.0
	github.com/aurimasniekis/go-x/netpolicy v0.3.2
	github.com/aurimasniekis/go-x/network/dns v0.2.0
	github.com/aurimasniekis/go-x/network/egress v0.3.2
	github.com/aurimasniekis/go-x/network/relay v0.1.0
	github.com/aurimasniekis/go-x/pki/ca v0.1.1
	github.com/aurimasniekis/go-x/pki/sqlstore v0.1.0
	github.com/aurimasniekis/go-x/pki/trust v0.1.0
	github.com/aurimasniekis/go-x/policy/core v0.3.0
	github.com/aurimasniekis/go-x/policy/live v0.2.0
	github.com/aurimasniekis/go-x/policy/revisions v0.2.0
	github.com/aurimasniekis/go-x/redact v0.1.2
	github.com/aurimasniekis/go-x/sqlitedb v0.3.1
	github.com/aurimasniekis/go-x/workload/bootstrap v0.3.0
	github.com/aurimasniekis/go-x/workload/core v0.1.0
	github.com/aurimasniekis/go-x/workload/docker v0.1.0
	github.com/aurimasniekis/go-x/workload/identity v0.1.0
	github.com/aurimasniekis/go-x/workload/isolation v0.3.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/aurimasniekis/go-x/clock v0.1.1 // indirect
	github.com/aurimasniekis/go-x/fsguard v0.1.0 // indirect
	github.com/aurimasniekis/go-x/outbox v0.5.0 // indirect
	github.com/aurimasniekis/go-x/pubsub v0.1.0 // indirect
	github.com/aurimasniekis/go-x/ulid v0.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/expr-lang/expr v1.18.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

tool github.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstrapbuild
