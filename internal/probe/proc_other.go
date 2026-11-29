//go:build !linux

package probe

// Only Linux has the /proc files the heartbeat reads.
const defaultProcRoot = ""
