//go:build !linux && !darwin

package main

func diskSpace(string) (uint64, uint64, bool) { return 0, 0, false }
func networkFS(string) (string, bool)         { return "", false }
