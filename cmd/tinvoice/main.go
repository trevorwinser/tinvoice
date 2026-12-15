// Command tinvoice is a small, self-hosted invoicing app.
package main

import "fmt"

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	fmt.Println("tinvoice", version)
}
