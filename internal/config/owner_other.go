//go:build !unix

package config

func ownershipHint(string) string { return "" }
