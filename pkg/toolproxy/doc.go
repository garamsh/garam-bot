// Package toolproxy is a place's tool proxy, interface 8 (api/tool-proxy/v1alpha1): it issues each
// bot's tool tokens to the place's issuer, and forwards a workspace's tool calls to each tool's MCP
// server with the tool's own credential, which it reads through its ports and never answers.
package toolproxy
