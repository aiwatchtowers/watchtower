//go:build !darwin

package main

// No answer: the tool runs on macOS only, in its sandbox.
func kernelSandbox(string, string) int { return -1 }

func backgroundBand() string { return "unknown" }
