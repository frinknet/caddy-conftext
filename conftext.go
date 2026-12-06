// Package caddyconftext is the root entry point for the caddy-conftext Caddy
// plugin. It has no code of its own; the blank import below is what registers
// the plugin's modules (the conftext handler directive and the templates
// functions) in an xcaddy build.
package caddyconftext

import (
	_ "github.com/frinknet/caddy-conftext/pkg/conftext"
)
