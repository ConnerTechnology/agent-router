// Package agentrouter embeds the global routing file so a release of `route`
// pins the routing it was built with.
package agentrouter

import _ "embed"

//go:embed routing.toml
var GlobalRouting []byte
