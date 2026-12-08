// Package containerworkspace implements the workspace provider interface
// (api/workspace/v1alpha1) over the Engine API of Docker or Podman, on a Unix socket of the host
// the provider runs on.
//
// One workspace is a container with no network but its loopback, unless Config.PublicNetwork gives
// it the namespace of a filtered holder container (ADR 0055), a named volume at
// v1alpha1.DataPath and a named volume that holds the file helper (cmd/workspacefile). The
// workspace's spec is recorded in the container's labels, so a restart of the provider keeps every
// workspace, and a Stop keeps the container and both volumes.
//
// With Config.LoginDir, a workspace of Config.LoginImage also mounts that host folder at LoginPath
// and keeps its HOME on the data volume (ADR 0056).
//
// With Config.PublicNetwork, a workspace is also narrowed to the destinations its spec's Egress
// rules name: the holder's filter permits the spec's prefixes and a DNS query to the resolvers on
// port 53, and refuses everything else (NET-1). The provider narrows by destination prefix, which is
// what the daemon writes: one rule per resolved address of a Bot's permissions.egress host, TCP and
// every port.
//
// The engine's local volumes have no size or snapshot: the provider reports Capabilities.Snapshot
// false, and Resources.DiskBytes is the data volume's size only as far as the host's disk is.
package containerworkspace
