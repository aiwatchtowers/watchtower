//go:build !darwin

package main

func kernelSandbox() error { return said("the tool runs on macOS only, in its sandbox") }

func backgroundBand() string { return "unknown" }
