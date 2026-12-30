// serverchen: a tiny static-site host with a password-protected admin page.
package main

import (
	"fmt"
	"os"

	"github.com/Lukasye/serverchen/internal/server"
)

func main() {
	if err := server.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
