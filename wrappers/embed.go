// Package wrappers embeds the client launcher in the proxy release.
package wrappers

import _ "embed"

//go:embed harness.sh
var Harness string
