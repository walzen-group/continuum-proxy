module github.com/walzen-group/continuum-proxy

go 1.24.0

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/coder/websocket v1.8.14
	github.com/walzen-group/continuum-proxy/protocol v0.0.0
)

replace github.com/walzen-group/continuum-proxy/protocol => ./protocol
