module github.com/BananaLabs-OSS/Pulp

go 1.25.13

require (
	github.com/BananaLabs-OSS/Pulp-ext-http v0.0.0
	github.com/BananaLabs-OSS/Pulp-ext-jwt v0.0.0
	github.com/BananaLabs-OSS/Pulp-ext-oauth v0.0.0
	github.com/BurntSushi/toml v1.6.0
	github.com/golang-jwt/jwt/v5 v5.3.1
	github.com/tetratelabs/wazero v1.11.0
	github.com/vmihailenco/msgpack/v5 v5.4.1
)

require github.com/BananaLabs-OSS/Fiber v0.0.0

require (
	github.com/BananaLabs-OSS/Pulp-ext-entropy v0.0.0
	github.com/BananaLabs-OSS/Pulp-ext-fs v0.0.0
	github.com/BananaLabs-OSS/Pulp-ext-sqlite v0.0.0
	github.com/BananaLabs-OSS/Pulp-ext-tcp v0.0.0
	github.com/BananaLabs-OSS/Pulp-ext-udp v0.0.0
	github.com/BananaLabs-OSS/Pulp-ext-workers v0.0.0
	github.com/coder/websocket v1.8.14 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/vmihailenco/tagparser/v2 v2.0.0 // indirect
	golang.org/x/sys v0.42.0 // indirect
	modernc.org/libc v1.70.0 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.11.0 // indirect
	modernc.org/sqlite v1.48.2
)

replace github.com/BananaLabs-OSS/Pulp-ext-http => ../extensions/http

replace github.com/BananaLabs-OSS/Pulp-ext-oauth => ../extensions/oauth

replace github.com/BananaLabs-OSS/Pulp-ext-jwt => ../extensions/jwt

replace github.com/BananaLabs-OSS/Pulp-ext-sqlite => ../extensions/sqlite

replace github.com/BananaLabs-OSS/Pulp-ext-entropy => ../extensions/entropy

replace github.com/BananaLabs-OSS/Pulp-ext-fs => ../extensions/fs

replace github.com/BananaLabs-OSS/Pulp-ext-udp => ../extensions/udp

replace github.com/BananaLabs-OSS/Pulp-ext-workers => ../extensions/workers

replace github.com/BananaLabs-OSS/Fiber => ../fiber

replace github.com/BananaLabs-OSS/Pulp-ext-tcp => ../extensions/tcp
