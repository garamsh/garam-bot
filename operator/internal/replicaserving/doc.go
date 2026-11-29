// Package replicaserving is what every replica of a service the chart runs shares to serve TLS: one
// serving certificate in a Secret, replaced by a successor published to a trust ConfigMap before any
// replica serves it, and one signing key, written once and read by every replica. The model gateway
// and the tool proxy both serve under it.
package replicaserving
