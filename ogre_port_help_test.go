package main

import "testing"

// The terminal proxy's port is the one number --ogre-port must never default
// to, which is the whole reason the move happened.
func TestTheAttachDefaultIsNotTheTerminalProxyPort(t *testing.T) {
	if defaultOgrePort == terminalProxyPort {
		t.Fatalf("defaultOgrePort (%d) is ogre's terminal proxy port: attach would take the "+
			"terminal's listener and the box would have no browser terminal", defaultOgrePort)
	}
}
