//go:build !darwin

package runtimeowner

func unrelatedMountWarnings(string) mountWarnings { return nil }
