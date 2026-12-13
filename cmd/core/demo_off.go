//go:build !demo

package main

// demoCommand: release builds carry no demo setup commands.
func demoCommand(string, []string) (int, bool) { return 0, false }
